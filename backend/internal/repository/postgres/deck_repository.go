package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/wit/wit-backend/internal/domain"
)

// DeckRepository is the pgx-backed implementation of domain.DeckRepository.
type DeckRepository struct {
	pool *pgxpool.Pool
}

// NewDeckRepository constructs a DeckRepository over the given pool.
func NewDeckRepository(pool *pgxpool.Pool) *DeckRepository {
	return &DeckRepository{pool: pool}
}

// Ensure interface compliance at compile time.
var _ domain.DeckRepository = (*DeckRepository)(nil)

const deckColumns = `id, title, coalesce(slug, ''), subtitle, author, year, category, industry, tags,
	source_type, source_value, description, cover_image, created_by, featured, view_count, created_at, updated_at`

func scanDeck(row pgx.Row) (*domain.Deck, error) {
	var d domain.Deck
	if err := row.Scan(
		&d.ID, &d.Title, &d.Slug, &d.Subtitle, &d.Author, &d.Year, &d.Category, &d.Industry, &d.Tags,
		&d.Source.Type, &d.Source.Value, &d.Description, &d.CoverImage, &d.CreatedBy,
		&d.Featured, &d.ViewCount, &d.CreatedAt, &d.UpdatedAt,
	); err != nil {
		return nil, err
	}
	if d.Tags == nil {
		d.Tags = []string{}
	}
	return &d, nil
}

func (r *DeckRepository) Create(ctx context.Context, d *domain.Deck) error {
	const q = `
		INSERT INTO decks (id, title, subtitle, author, year, category, industry, tags,
			source_type, source_value, description, cover_image, created_by, featured,
			view_count, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`
	_, err := r.pool.Exec(ctx, q,
		d.ID, d.Title, d.Subtitle, d.Author, d.Year, d.Category, d.Industry, d.Tags,
		d.Source.Type, d.Source.Value, d.Description, d.CoverImage, d.CreatedBy, d.Featured,
		d.ViewCount, d.CreatedAt, d.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert deck: %w", mapWriteErr(err))
	}
	return nil
}

func (r *DeckRepository) GetByID(ctx context.Context, id uuid.UUID) (*domain.Deck, error) {
	q := `SELECT ` + deckColumns + ` FROM decks WHERE id = $1`
	d, err := scanDeck(r.pool.QueryRow(ctx, q, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: deck %s", domain.ErrNotFound, id)
		}
		return nil, fmt.Errorf("query deck by id: %w", err)
	}
	return d, nil
}

// GetBySlug resolves a readable share link.
//
// One query, both names: the deck whose current slug this is, or — through
// deck_slugs — the deck that used to be called this. Written as a join rather
// than "try decks, then try the alias table" so a rename can never be observed
// half-applied by a request that arrives between the two lookups.
func (r *DeckRepository) GetBySlug(ctx context.Context, slug string) (*domain.Deck, error) {
	// A subquery rather than a join, so this can reuse deckColumns as-is: a
	// join would need every column qualified with a table alias, and the list
	// contains an expression, not only bare names.
	q := `SELECT ` + deckColumns + `
	        FROM decks
	       WHERE id = (SELECT deck_id FROM deck_slugs WHERE slug = $1)`
	d, err := scanDeck(r.pool.QueryRow(ctx, q, slug))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: no deck at /d/%s", domain.ErrNotFound, slug)
		}
		return nil, fmt.Errorf("query deck by slug: %w", err)
	}
	return d, nil
}

// ClaimSlug points the deck at a new name and remembers it has held it.
//
// Both writes or neither: a decks.slug that no deck_slugs row backs would be a
// link the resolver above cannot follow — the deck would be renamed to an
// address that 404s.
func (r *DeckRepository) ClaimSlug(ctx context.Context, deckID uuid.UUID, slug string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("claim slug: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op once committed

	if slug != "" {
		// ON CONFLICT DO NOTHING covers the deck re-claiming a name it already
		// holds, which is what an edit that did not touch the slug looks like
		// from here. RowsAffected of 0 then means the row exists — and it
		// belongs to somebody else, because a row of this deck's own would
		// have been the harmless case.
		tag, err := tx.Exec(ctx,
			`INSERT INTO deck_slugs (slug, deck_id) VALUES ($1, $2)
			 ON CONFLICT (slug) DO NOTHING`, slug, deckID)
		if err != nil {
			return fmt.Errorf("claim slug: %w", mapWriteErr(err))
		}
		if tag.RowsAffected() == 0 {
			var owner uuid.UUID
			if err := tx.QueryRow(ctx, `SELECT deck_id FROM deck_slugs WHERE slug = $1`, slug).Scan(&owner); err != nil {
				return fmt.Errorf("claim slug: %w", err)
			}
			if owner != deckID {
				return fmt.Errorf("%w: /d/%s is already taken", domain.ErrConflict, slug)
			}
		}
	}

	var current any
	if slug != "" {
		current = slug
	}
	tag, err := tx.Exec(ctx, `UPDATE decks SET slug = $2 WHERE id = $1`, deckID, current)
	if err != nil {
		return fmt.Errorf("set deck slug: %w", mapWriteErr(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: deck %s", domain.ErrNotFound, deckID)
	}
	return tx.Commit(ctx)
}

// escapeLike makes a user's search string literal.
//
// % and _ are ILIKE wildcards, so a search for "50%" or "a_b" would otherwise
// match far more than the person typed — searching for "%" alone matched the
// entire catalog. Backslash is escaped first, or it would corrupt the escapes
// added after it.
func escapeLike(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "%", `\%`)
	s = strings.ReplaceAll(s, "_", `\_`)
	return s
}

// searchClause is what `?search=` matches, shared by List and Count so a page
// and the X-Total-Count above it can never disagree about which decks matched.
//
// Tags are in it because they are part of what a deck is called: someone
// searching "AI" means the decks tagged AI, and without this the server
// answered with only the ones that happened to say it in their title — while
// the client's own offline fallback filter *did* match tags, so the two
// disagreed about the same query depending on whether the API answered.
//
// array_to_string rather than unnest, to keep this a single expression that
// ORs with the other conditions. A tag list is a handful of short words.
const searchClause = "(title ILIKE $%d OR subtitle ILIKE $%d OR author ILIKE $%d" +
	" OR description ILIKE $%d OR array_to_string(tags, ' ') ILIKE $%d)"

func (r *DeckRepository) List(ctx context.Context, f domain.DeckFilter) ([]*domain.Deck, error) {
	var (
		conds []string
		args  []any
		i     = 1
	)

	if f.Search != "" {
		conds = append(conds, fmt.Sprintf(searchClause, i, i, i, i, i))
		args = append(args, "%"+escapeLike(f.Search)+"%")
		i++
	}
	if f.Category != "" {
		conds = append(conds, fmt.Sprintf("category = $%d", i))
		args = append(args, f.Category)
		i++
	}
	if f.Industry != "" {
		conds = append(conds, fmt.Sprintf("industry = $%d", i))
		args = append(args, f.Industry)
		i++
	}
	if f.SourceType != "" {
		conds = append(conds, fmt.Sprintf("source_type = $%d", i))
		args = append(args, f.SourceType)
		i++
	}
	if f.Featured != nil {
		conds = append(conds, fmt.Sprintf("featured = $%d", i))
		args = append(args, *f.Featured)
		i++
	}
	if f.CreatedBy != nil {
		conds = append(conds, fmt.Sprintf("created_by = $%d", i))
		args = append(args, *f.CreatedBy)
		i++
	}
	if len(f.IDs) > 0 {
		conds = append(conds, fmt.Sprintf("id = ANY($%d)", i))
		args = append(args, f.IDs)
		i++
	}

	q := `SELECT ` + deckColumns + ` FROM decks`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY " + orderBy(f.Sort)

	if f.Limit > 0 {
		q += fmt.Sprintf(" LIMIT $%d", i)
		args = append(args, f.Limit)
		i++
	}
	if f.Offset > 0 {
		q += fmt.Sprintf(" OFFSET $%d", i)
		args = append(args, f.Offset)
		i++
	}

	rows, err := r.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query decks: %w", err)
	}
	defer rows.Close()

	var decks []*domain.Deck
	for rows.Next() {
		d, err := scanDeck(rows)
		if err != nil {
			return nil, fmt.Errorf("scan deck: %w", err)
		}
		decks = append(decks, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate decks: %w", err)
	}
	return decks, nil
}

func (r *DeckRepository) Update(ctx context.Context, d *domain.Deck) error {
	const q = `
		UPDATE decks
		SET title = $2, subtitle = $3, author = $4, year = $5, category = $6, industry = $7,
			tags = $8, source_type = $9, source_value = $10, description = $11,
			cover_image = $12, featured = $13, updated_at = $14
		WHERE id = $1`
	tag, err := r.pool.Exec(ctx, q,
		d.ID, d.Title, d.Subtitle, d.Author, d.Year, d.Category, d.Industry,
		d.Tags, d.Source.Type, d.Source.Value, d.Description, d.CoverImage,
		d.Featured, d.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("update deck: %w", mapWriteErr(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: deck %s", domain.ErrNotFound, d.ID)
	}
	return nil
}

func (r *DeckRepository) Delete(ctx context.Context, id uuid.UUID) error {
	const q = `DELETE FROM decks WHERE id = $1`
	tag, err := r.pool.Exec(ctx, q, id)
	if err != nil {
		return fmt.Errorf("delete deck: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%w: deck %s", domain.ErrNotFound, id)
	}
	return nil
}

func (r *DeckRepository) IncrementViews(ctx context.Context, id uuid.UUID) (*domain.Deck, error) {
	q := `
		UPDATE decks
		SET view_count = view_count + 1, updated_at = now()
		WHERE id = $1
		RETURNING ` + deckColumns
	d, err := scanDeck(r.pool.QueryRow(ctx, q, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, fmt.Errorf("%w: deck %s", domain.ErrNotFound, id)
		}
		return nil, fmt.Errorf("increment deck views: %w", err)
	}
	return d, nil
}

// orderBy maps a validated DeckSort to SQL. The input is a closed set from the
// domain, so this never interpolates caller-supplied text.
//
// Every ordering is tie-broken by id: without it, rows with equal sort keys can
// come back in a different order between pages, which makes a paginated client
// skip or repeat rows.
func orderBy(s domain.DeckSort) string {
	switch s {
	case domain.SortOldest:
		return "created_at ASC, id ASC"
	case domain.SortMostViews:
		return "view_count DESC, id ASC"
	case domain.SortTitle:
		return "lower(title) ASC, id ASC"
	default:
		return "created_at DESC, id DESC"
	}
}

// Count returns how many decks match the filter, ignoring limit/offset. It is
// what lets a client know there are more pages without fetching them.
func (r *DeckRepository) Count(ctx context.Context, f domain.DeckFilter) (int, error) {
	var (
		conds []string
		args  []any
		i     = 1
	)

	if f.Search != "" {
		conds = append(conds, fmt.Sprintf(searchClause, i, i, i, i, i))
		args = append(args, "%"+escapeLike(f.Search)+"%")
		i++
	}
	if f.Category != "" {
		conds = append(conds, fmt.Sprintf("category = $%d", i))
		args = append(args, f.Category)
		i++
	}
	if f.Industry != "" {
		conds = append(conds, fmt.Sprintf("industry = $%d", i))
		args = append(args, f.Industry)
		i++
	}
	if f.SourceType != "" {
		conds = append(conds, fmt.Sprintf("source_type = $%d", i))
		args = append(args, f.SourceType)
		i++
	}
	if f.Featured != nil {
		conds = append(conds, fmt.Sprintf("featured = $%d", i))
		args = append(args, *f.Featured)
		i++
	}
	if f.CreatedBy != nil {
		conds = append(conds, fmt.Sprintf("created_by = $%d", i))
		args = append(args, *f.CreatedBy)
		i++
	}
	if len(f.IDs) > 0 {
		conds = append(conds, fmt.Sprintf("id = ANY($%d)", i))
		args = append(args, f.IDs)
		i++
	}

	q := "SELECT count(*) FROM decks"
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}

	var n int
	if err := r.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("count decks: %w", err)
	}
	return n, nil
}

// Stats aggregates the whole catalog in one round trip, so the browse UI can
// show per-category and per-industry counts without downloading any decks.
func (r *DeckRepository) Stats(ctx context.Context) (*domain.DeckStats, error) {
	// One round trip for every aggregate the browse and admin screens need.
	// 'total' is computed here rather than summed from the category buckets so
	// decks with no category still count.
	const q = `
		SELECT 'category' AS kind, category AS key, count(*) AS n FROM decks GROUP BY category
		UNION ALL
		SELECT 'industry', industry, count(*) FROM decks GROUP BY industry
		UNION ALL
		SELECT 'total', '', count(*) FROM decks
		UNION ALL
		SELECT 'featured', '', count(*) FROM decks WHERE featured
		UNION ALL
		SELECT 'views', '', coalesce(sum(view_count), 0) FROM decks
		UNION ALL
		-- One row per distinct tag. The search screen offers the real ones
		-- rather than a list of examples written into the frontend, and the
		-- client holds only a page of decks so it cannot work them out.
		SELECT 'tag', t, count(*) FROM decks, unnest(tags) AS t GROUP BY t`

	rows, err := r.pool.Query(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("query deck stats: %w", err)
	}
	defer rows.Close()

	out := &domain.DeckStats{
		ByCategory: map[string]int{},
		ByIndustry: map[string]int{},
		ByTag:      map[string]int{},
	}
	for rows.Next() {
		var kind, key string
		var n int
		if err := rows.Scan(&kind, &key, &n); err != nil {
			return nil, fmt.Errorf("scan deck stats: %w", err)
		}
		switch kind {
		case "total":
			out.Total = n
		case "featured":
			out.Featured = n
		case "views":
			out.TotalViews = int64(n)
		case "category":
			// Untagged decks still count in the total; they just have no bucket.
			if key != "" {
				out.ByCategory[key] = n
			}
		case "industry":
			if key != "" {
				out.ByIndustry[key] = n
			}
		case "tag":
			if key != "" {
				out.ByTag[key] = n
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate deck stats: %w", err)
	}
	return out, nil
}

// CountByCreator returns how many decks an account has added.
func (r *DeckRepository) CountByCreator(ctx context.Context, userID uuid.UUID) (int, error) {
	const q = `SELECT count(*) FROM decks WHERE created_by = $1`
	var n int
	if err := r.pool.QueryRow(ctx, q, userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count decks by creator: %w", err)
	}
	return n, nil
}

// SetImages replaces a deck's photo list.
//
// Delete-then-insert inside one transaction, which for a list somebody has
// just reordered in a form is both the simplest thing to write and the only
// one that cannot leave a half-applied order behind. The lists are small — a
// gallery is photos of one project, not an archive.
func (r *DeckRepository) SetImages(ctx context.Context, deckID uuid.UUID, images []domain.DeckImage) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin set images: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op once committed

	if _, err := tx.Exec(ctx, `DELETE FROM deck_images WHERE deck_id = $1`, deckID); err != nil {
		return fmt.Errorf("clear deck images: %w", err)
	}

	const ins = `INSERT INTO deck_images (deck_id, url, name, sort_order) VALUES ($1, $2, $3, $4)`
	for i, img := range images {
		// Position comes from the order they arrived in, not from whatever the
		// client put in sortOrder. The list is the order.
		if _, err := tx.Exec(ctx, ins, deckID, img.URL, img.Name, i*10); err != nil {
			return fmt.Errorf("insert deck image: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit set images: %w", err)
	}
	return nil
}

// ImagesByDeck loads the photos for several decks at once.
func (r *DeckRepository) ImagesByDeck(ctx context.Context, deckIDs []uuid.UUID) (map[uuid.UUID][]domain.DeckImage, error) {
	out := map[uuid.UUID][]domain.DeckImage{}
	if len(deckIDs) == 0 {
		return out, nil
	}

	const q = `SELECT id, deck_id, url, name, sort_order
	             FROM deck_images
	            WHERE deck_id = ANY($1)
	            ORDER BY deck_id, sort_order, id`
	rows, err := r.pool.Query(ctx, q, deckIDs)
	if err != nil {
		return nil, fmt.Errorf("list deck images: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var deckID uuid.UUID
		var img domain.DeckImage
		if err := rows.Scan(&img.ID, &deckID, &img.URL, &img.Name, &img.SortOrder); err != nil {
			return nil, fmt.Errorf("scan deck image: %w", err)
		}
		out[deckID] = append(out[deckID], img)
	}
	return out, rows.Err()
}
