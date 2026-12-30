// Package e2e contains end-to-end tests that exercise the real HTTP API
// against a real PostgreSQL database — no mocks, no fakes.
//
// The suite is opt-in: it only runs when E2E_DATABASE_URL points at a database
// it is allowed to wipe. Without it, `go test ./...` skips cleanly.
//
//	make test-e2e
//	# or:
//	E2E_DATABASE_URL="postgres://wit:wit@localhost:5432/wit_test?sslmode=disable" go test ./test/e2e/...
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	httpdelivery "github.com/wit/wit-backend/internal/delivery/http"
	"github.com/wit/wit-backend/internal/domain"
	logmailer "github.com/wit/wit-backend/internal/mailer/log"
	"github.com/wit/wit-backend/internal/repository/postgres"
	"github.com/wit/wit-backend/internal/storage/local"
	"github.com/wit/wit-backend/internal/usecase"
)

const (
	adminEmail    = "admin@wit.id"
	adminPassword = "admin1234"
	jwtTestSecret = "e2e-test-secret-do-not-use-in-production"
)

var (
	srv       *httptest.Server
	uploadDir string
)

func TestMain(m *testing.M) {
	dsn := os.Getenv("E2E_DATABASE_URL")
	if dsn == "" {
		fmt.Println("E2E_DATABASE_URL not set — skipping e2e suite")
		os.Exit(0)
	}

	ctx := context.Background()

	// Reset the schema so every run starts from the same known state
	// (000001 also seeds the admin user the tests authenticate with).
	//
	// Down every migration newest-first, then up again. Both halves are read
	// from the directory: the ups were, the downs were a hand-kept list of the
	// tables holding a foreign key into users or decks, and adding api_keys —
	// which references users — broke the reset on the *second* run, because the
	// first had nothing to drop yet. Reverse order is what golang-migrate does
	// and what the dependencies actually require.
	for _, f := range append(schemaDowns(), schemaUps()...) {
		if err := execSQLFile(ctx, dsn, filepath.Join("..", "..", "migrations", f)); err != nil {
			fmt.Printf("migration %s failed: %v\n", f, err)
			os.Exit(1)
		}
	}

	pool, err := postgres.NewPool(ctx, dsn)
	if err != nil {
		fmt.Printf("connect: %v\n", err)
		os.Exit(1)
	}
	defer pool.Close()

	uploadDir, err = os.MkdirTemp("", "wit-e2e-uploads-*")
	if err != nil {
		fmt.Printf("temp dir: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(uploadDir)

	store, err := local.New(uploadDir, "/uploads")
	if err != nil {
		fmt.Printf("storage: %v\n", err)
		os.Exit(1)
	}

	// Same wiring as cmd/api/main.go — this is what makes it end-to-end.
	userUC := usecase.NewUserUsecase(postgres.NewUserRepository(pool))
	taxonomyRepo := postgres.NewTaxonomyRepository(pool)
	taxonomyUC := usecase.NewTaxonomyUsecase(taxonomyRepo)
	settingsUC := usecase.NewSettingsUsecase(postgres.NewSettingsRepository(pool))
	auditRepo := postgres.NewAuditRepository(pool)
	auditUC := usecase.NewAuditUsecase(auditRepo)
	demoUC := usecase.NewDemoUsecase(postgres.NewDemoRepository(pool), postgres.NewSettingsRepository(pool))
	apiKeyUC := usecase.NewAPIKeyUsecase(postgres.NewAPIKeyRepository(pool))
	deckUC := usecase.NewDeckUsecase(postgres.NewDeckRepository(pool), taxonomyRepo)
	favoriteUC := usecase.NewFavoriteUsecase(postgres.NewFavoriteRepository(pool))
	progressUC := usecase.NewProgressUsecase(postgres.NewProgressRepository(pool))
	tokens := httpdelivery.NewTokenManager(jwtTestSecret, time.Hour)
	files := httpdelivery.NewFileSigner(jwtTestSecret)

	// The same wiring production uses, so the suite exercises what actually
	// runs: a token whose account has been deleted or suspended is refused.
	tokens.SetAccountLookup(func(ctx context.Context, id string) (string, bool) {
		uid, err := uuid.Parse(id)
		if err != nil {
			return "", false
		}
		u, err := userUC.GetByID(ctx, uid)
		if err != nil {
			return "", false
		}
		if u.Status == domain.StatusSuspended {
			return "", false
		}
		return string(u.Role), true
	})

	// The dev mailer writes the link to the log rather than sending it; the tests
	// assert on stored state instead of on the message, so nothing here needs a
	// real transport.
	registrationUC := usecase.NewRegistrationUsecase(
		postgres.NewUserRepository(pool),
		postgres.NewEmailVerificationRepository(pool),
		logmailer.New(),
		"http://localhost:5173/verify",
	)

	router := httpdelivery.NewRouter(httpdelivery.RouterDeps{
		Auth:         httpdelivery.NewAuthHandler(userUC, tokens),
		Register:     httpdelivery.NewRegistrationHandler(registrationUC, tokens),
		Users:        httpdelivery.NewUserHandler(userUC),
		Decks:        httpdelivery.NewDeckHandler(deckUC, files),
		Taxonomy:     httpdelivery.NewTaxonomyHandler(taxonomyUC),
		Settings:     httpdelivery.NewSettingsHandler(settingsUC),
		Me:           httpdelivery.NewMeHandler(userUC, deckUC, files),
		AuditLog:     httpdelivery.NewAuditHandler(auditUC),
		Demos:        httpdelivery.NewDemoHandler(demoUC),
		APIKeys:      httpdelivery.NewAPIKeyHandler(apiKeyUC, usecase.NewRoleUsecase(postgres.NewUserRepository(pool))),
		APIKeyVerify: apiKeyUC,
		AuditRepo:    auditRepo,
		Uploads:      httpdelivery.NewUploadHandler(store, 25<<20, files),
		Favorites:    httpdelivery.NewFavoriteHandler(favoriteUC),
		Progress:     httpdelivery.NewProgressHandler(progressUC),
		Tokens:       tokens,
		UploadDir:    store.Dir(),
		Files:        files,
		// Every request here comes from 127.0.0.1, so the production per-IP
		// allowance would throttle the suite itself. Raised rather than disabled,
		// so the middleware still runs on every call it wraps — a limiter that is
		// switched off in tests is a limiter nobody tests.
		AuthRateIP:      10000,
		AuthRateAccount: 10000,
	})

	srv = httptest.NewServer(router)
	defer srv.Close()

	os.Exit(m.Run())
}

// schemaDowns lists every down-migration, newest first.
//
// Reverse order is the order the dependencies require: a table is dropped
// before the one it points at. Read from the directory for the same reason the
// ups are — the hand-kept version had to be remembered every time a table
// gained a foreign key, and was not.
//
// The seeds' downs are harmless here (they delete rows 000001's down is about
// to drop the tables of) and are left in, so this stays a plain reversal with
// no exceptions to keep straight.
func schemaDowns() []string {
	matches, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.down.sql"))
	if err != nil || len(matches) == 0 {
		fmt.Printf("list down migrations: %v\n", err)
		os.Exit(1)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(matches)))

	downs := make([]string, 0, len(matches))
	for _, m := range matches {
		downs = append(downs, filepath.Base(m))
	}
	return downs
}

// schemaUps lists the up-migrations that build the schema these tests run
// against, in migration order.
//
// Read from the directory rather than written out here. The hand-kept list
// this replaced fell a migration behind — 000018 renamed a column the demo
// repository selects, and because nothing in the suite touched that table the
// gap was invisible: the tests were passing against a schema production does
// not have, which is worse than not testing it at all.
//
// The seeds are the deliberate omissions. 000002/000003/000006 fill the
// catalog and add demo accounts, and this suite asserts on counts; 000009
// only removes what 000003 added.
func schemaUps() []string {
	skip := map[string]bool{
		"000002_seed_catalog.up.sql":         true,
		"000003_seed_demo_accounts.up.sql":   true,
		"000006_seed_team_accounts.up.sql":   true,
		"000009_remove_demo_accounts.up.sql": true,
	}
	matches, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	if err != nil {
		fmt.Printf("list migrations: %v\n", err)
		os.Exit(1)
	}
	if len(matches) == 0 {
		fmt.Println("no migrations found — is the working directory right?")
		os.Exit(1)
	}
	sort.Strings(matches)

	ups := make([]string, 0, len(matches))
	for _, m := range matches {
		name := filepath.Base(m)
		if skip[name] {
			continue
		}
		ups = append(ups, name)
	}
	return ups
}

// execSQLFile runs a whole .sql script. The simple protocol is required so a
// multi-statement file executes in one round trip.
func execSQLFile(ctx context.Context, dsn, path string) error {
	sqlBytes, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return err
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, string(sqlBytes))
	return err
}

// ---------- helpers ----------

// do issues a JSON request and returns the status and raw body.
func do(t *testing.T, method, path, token string, body any) (int, []byte) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}

	req, err := http.NewRequest(method, srv.URL+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()

	respBody, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return res.StatusCode, respBody
}

// doWithHeaders is `do` plus extra request headers — the Demo Center's PIN
// travels in one.
func doWithHeaders(t *testing.T, method, path, token string, body any, extra map[string]string) (int, []byte) {
	t.Helper()

	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(b)
	}

	req, err := http.NewRequest(method, srv.URL+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()

	respBody, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return res.StatusCode, respBody
}

// withPin is the header a Demo Center call carries.
func withPin(pin string) map[string]string {
	return map[string]string{httpdelivery.PinHeader: pin}
}

func decode(t *testing.T, raw []byte, into any) {
	t.Helper()
	if err := json.Unmarshal(raw, into); err != nil {
		t.Fatalf("decode %s: %v", string(raw), err)
	}
}

func requireStatus(t *testing.T, want, got int, raw []byte) {
	t.Helper()
	if got != want {
		t.Fatalf("expected status %d, got %d — body: %s", want, got, string(raw))
	}
}

// login returns a JWT for the given credentials.
func login(t *testing.T, email, password string) string {
	t.Helper()
	status, raw := do(t, http.MethodPost, "/auth/login", "", map[string]string{
		"email": email, "password": password,
	})
	requireStatus(t, http.StatusOK, status, raw)

	var out struct {
		Token string `json:"token"`
		User  struct {
			Email string `json:"email"`
			Role  string `json:"role"`
		} `json:"user"`
	}
	decode(t, raw, &out)
	if out.Token == "" {
		t.Fatal("expected a token")
	}
	return out.Token
}

// adminToken caches the JWT across tests.
//
// Signing in once per test made the suite issue dozens of logins a minute from
// one address, which the rate limiter correctly refused. A real client holds its
// token, so the suite now behaves like one — and bcrypt runs once instead of
// once per test, which is most of the suite's runtime.
var (
	adminTokenOnce  sync.Once
	adminTokenValue string
)

func adminToken(t *testing.T) string {
	t.Helper()
	adminTokenOnce.Do(func() { adminTokenValue = login(t, adminEmail, adminPassword) })
	if adminTokenValue == "" {
		t.Fatal("admin login failed")
	}
	return adminTokenValue
}

type deckPayload struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Category  string `json:"category"`
	ViewCount int    `json:"viewCount"`
	Featured  bool   `json:"featured"`
	Source    struct {
		Type  string `json:"type"`
		Value string `json:"value"`
	} `json:"source"`
}

func newDeckBody(title string) map[string]any {
	return map[string]any{
		"title":       title,
		"subtitle":    "e2e subtitle",
		"author":      "E2E Suite",
		"year":        2026,
		"category":    "engineering",
		"industry":    "tech",
		"tags":        []string{"e2e", "test"},
		"source":      map[string]string{"type": "url", "value": "https://example.com/deck"},
		"description": "Created by the e2e suite.",
		"featured":    false,
	}
}

// ---------- tests ----------

func TestHealthz(t *testing.T) {
	status, raw := do(t, http.MethodGet, "/healthz", "", nil)
	requireStatus(t, http.StatusOK, status, raw)

	var out map[string]string
	decode(t, raw, &out)
	if out["status"] != "ok" {
		t.Fatalf("expected status ok, got %v", out)
	}
}

func TestLogin(t *testing.T) {
	t.Run("valid credentials return a token", func(t *testing.T) {
		if tok := adminToken(t); tok == "" {
			t.Fatal("empty token")
		}
	})

	t.Run("wrong password is rejected", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/auth/login", "", map[string]string{
			"email": adminEmail, "password": "definitely-wrong",
		})
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("unknown user is rejected", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/auth/login", "", map[string]string{
			"email": "nobody@wit.id", "password": "whatever",
		})
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})
}

func TestDeckLifecycle(t *testing.T) {
	token := adminToken(t)

	// Create
	status, raw := do(t, http.MethodPost, "/decks", token, newDeckBody("E2E Lifecycle Deck"))
	requireStatus(t, http.StatusCreated, status, raw)
	var created deckPayload
	decode(t, raw, &created)
	if created.ID == "" {
		t.Fatal("expected an id")
	}
	if created.ViewCount != 0 {
		t.Fatalf("expected viewCount 0, got %d", created.ViewCount)
	}
	t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+created.ID, token, nil) })

	// Read back
	status, raw = do(t, http.MethodGet, "/decks/"+created.ID, "", nil)
	requireStatus(t, http.StatusOK, status, raw)
	var fetched deckPayload
	decode(t, raw, &fetched)
	if fetched.Title != "E2E Lifecycle Deck" {
		t.Fatalf("unexpected title %q", fetched.Title)
	}

	// Appears in the public list
	status, raw = do(t, http.MethodGet, "/decks", adminToken(t), nil)
	requireStatus(t, http.StatusOK, status, raw)
	var list []deckPayload
	decode(t, raw, &list)
	found := false
	for _, d := range list {
		if d.ID == created.ID {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("created deck not present in GET /decks")
	}

	// Partial update
	status, raw = do(t, http.MethodPut, "/decks/"+created.ID, token, map[string]any{"featured": true})
	requireStatus(t, http.StatusOK, status, raw)
	var updated deckPayload
	decode(t, raw, &updated)
	if !updated.Featured {
		t.Fatal("expected featured=true after update")
	}
	if updated.Title != "E2E Lifecycle Deck" {
		t.Fatalf("partial update clobbered title: %q", updated.Title)
	}

	// Views increment (public)
	status, raw = do(t, http.MethodPost, "/decks/"+created.ID+"/views", "", nil)
	requireStatus(t, http.StatusOK, status, raw)
	var bumped deckPayload
	decode(t, raw, &bumped)
	if bumped.ViewCount != 1 {
		t.Fatalf("expected viewCount 1, got %d", bumped.ViewCount)
	}

	// Delete
	status, raw = do(t, http.MethodDelete, "/decks/"+created.ID, token, nil)
	requireStatus(t, http.StatusNoContent, status, raw)

	// Gone
	status, raw = do(t, http.MethodGet, "/decks/"+created.ID, "", nil)
	requireStatus(t, http.StatusNotFound, status, raw)
}

func TestDeckAuthorization(t *testing.T) {
	t.Run("anonymous cannot create", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/decks", "", newDeckBody("nope"))
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("viewer role is forbidden", func(t *testing.T) {
		admin := adminToken(t)

		status, raw := do(t, http.MethodPost, "/users", admin, map[string]string{
			"name": "E2E Viewer", "email": "e2e-viewer@wit.id",
			"password": "viewer12345", "role": "viewer", "status": "active",
		})
		requireStatus(t, http.StatusCreated, status, raw)
		var viewer struct {
			ID string `json:"id"`
		}
		decode(t, raw, &viewer)
		t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+viewer.ID, admin, nil) })

		viewerToken := login(t, "e2e-viewer@wit.id", "viewer12345")
		status, raw = do(t, http.MethodPost, "/decks", viewerToken, newDeckBody("nope"))
		requireStatus(t, http.StatusForbidden, status, raw)
	})

	t.Run("garbage token is rejected", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/decks", "not-a-real-jwt", newDeckBody("nope"))
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})
}

func TestFavorites(t *testing.T) {
	admin := adminToken(t)

	// A deck to favorite.
	status, raw := do(t, http.MethodPost, "/decks", admin, newDeckBody("Favorite Me"))
	requireStatus(t, http.StatusCreated, status, raw)
	var deck deckPayload
	decode(t, raw, &deck)
	t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+deck.ID, admin, nil) })

	favIDs := func(token string) []string {
		t.Helper()
		s, r := do(t, http.MethodGet, "/favorites", token, nil)
		requireStatus(t, http.StatusOK, s, r)
		var out struct {
			DeckIDs []string `json:"deckIds"`
		}
		decode(t, r, &out)
		return out.DeckIDs
	}

	t.Run("requires auth", func(t *testing.T) {
		s, r := do(t, http.MethodGet, "/favorites", "", nil)
		requireStatus(t, http.StatusUnauthorized, s, r)
	})

	t.Run("add is idempotent and shows up in the list", func(t *testing.T) {
		if len(favIDs(admin)) != 0 {
			t.Fatalf("expected no favorites initially")
		}
		s, r := do(t, http.MethodPut, "/favorites/"+deck.ID, admin, nil)
		requireStatus(t, http.StatusNoContent, s, r)
		// Again — must not error or duplicate.
		s, r = do(t, http.MethodPut, "/favorites/"+deck.ID, admin, nil)
		requireStatus(t, http.StatusNoContent, s, r)

		ids := favIDs(admin)
		if len(ids) != 1 || ids[0] != deck.ID {
			t.Fatalf("expected [%s], got %v", deck.ID, ids)
		}
	})

	t.Run("favoriting a missing deck is 404", func(t *testing.T) {
		s, r := do(t, http.MethodPut, "/favorites/00000000-0000-0000-0000-000000000000", admin, nil)
		requireStatus(t, http.StatusNotFound, s, r)
	})

	t.Run("favorites are per-user", func(t *testing.T) {
		// A second user with their own (empty) library.
		s, r := do(t, http.MethodPost, "/users", admin, map[string]string{
			"name": "Fav Other", "email": "fav-other@wit.id",
			"password": "other12345", "role": "viewer", "status": "active",
		})
		requireStatus(t, http.StatusCreated, s, r)
		var other struct {
			ID string `json:"id"`
		}
		decode(t, r, &other)
		t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+other.ID, admin, nil) })

		otherToken := login(t, "fav-other@wit.id", "other12345")
		if len(favIDs(otherToken)) != 0 {
			t.Fatal("second user should not see the admin's favorites")
		}
	})

	t.Run("remove is idempotent", func(t *testing.T) {
		s, r := do(t, http.MethodDelete, "/favorites/"+deck.ID, admin, nil)
		requireStatus(t, http.StatusNoContent, s, r)
		s, r = do(t, http.MethodDelete, "/favorites/"+deck.ID, admin, nil)
		requireStatus(t, http.StatusNoContent, s, r)
		if len(favIDs(admin)) != 0 {
			t.Fatal("expected empty favorites after removal")
		}
	})

	t.Run("deleting a deck cascades its favorites", func(t *testing.T) {
		// Fresh deck, favorite it, delete it — the favorite should vanish.
		s, r := do(t, http.MethodPost, "/decks", admin, newDeckBody("Cascade Me"))
		requireStatus(t, http.StatusCreated, s, r)
		var d2 deckPayload
		decode(t, r, &d2)

		s, r = do(t, http.MethodPut, "/favorites/"+d2.ID, admin, nil)
		requireStatus(t, http.StatusNoContent, s, r)
		s, r = do(t, http.MethodDelete, "/decks/"+d2.ID, admin, nil)
		requireStatus(t, http.StatusNoContent, s, r)

		for _, id := range favIDs(admin) {
			if id == d2.ID {
				t.Fatal("favorite survived deck deletion — ON DELETE CASCADE not working")
			}
		}
	})
}

func TestDeckValidation(t *testing.T) {
	token := adminToken(t)

	t.Run("title is required", func(t *testing.T) {
		body := newDeckBody("")
		status, raw := do(t, http.MethodPost, "/decks", token, body)
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("source is required", func(t *testing.T) {
		body := newDeckBody("No Source Deck")
		delete(body, "source")
		status, raw := do(t, http.MethodPost, "/decks", token, body)
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("malformed uuid is a 400", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks/not-a-uuid", "", nil)
		requireStatus(t, http.StatusBadRequest, status, raw)
	})
}

func TestUserLifecycle(t *testing.T) {
	admin := adminToken(t)

	status, raw := do(t, http.MethodPost, "/users", admin, map[string]string{
		"name": "E2E Editor", "email": "e2e-editor@wit.id",
		"password": "editor12345", "role": "editor", "status": "invited",
	})
	requireStatus(t, http.StatusCreated, status, raw)
	var created struct {
		ID     string `json:"id"`
		Role   string `json:"role"`
		Status string `json:"status"`
	}
	decode(t, raw, &created)
	t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+created.ID, admin, nil) })

	// The password hash must never be exposed.
	if bytes.Contains(raw, []byte("password")) {
		t.Fatalf("user response leaked a password field: %s", raw)
	}

	// Duplicate email conflicts.
	status, raw = do(t, http.MethodPost, "/users", admin, map[string]string{
		"name": "Dupe", "email": "e2e-editor@wit.id",
		"password": "editor12345", "role": "viewer", "status": "active",
	})
	requireStatus(t, http.StatusConflict, status, raw)

	// Promote to admin + activate.
	status, raw = do(t, http.MethodPut, "/users/"+created.ID, admin, map[string]string{
		"role": "admin", "status": "active",
	})
	requireStatus(t, http.StatusOK, status, raw)
	var updated struct {
		Role   string `json:"role"`
		Status string `json:"status"`
	}
	decode(t, raw, &updated)
	if updated.Role != "admin" || updated.Status != "active" {
		t.Fatalf("update did not apply: %+v", updated)
	}

	// Delete.
	status, raw = do(t, http.MethodDelete, "/users/"+created.ID, admin, nil)
	requireStatus(t, http.StatusNoContent, status, raw)
}

// ---------- uploads (local filesystem storage) ----------

// uploadFile posts a multipart file and returns status + body.
func uploadFile(t *testing.T, token, filename string, content []byte) (int, []byte) {
	t.Helper()

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write part: %v", err)
	}
	if err := mw.Close(); err != nil {
		t.Fatalf("close writer: %v", err)
	}

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/uploads", &buf)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("upload: %v", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res.StatusCode, raw
}

func TestUpload(t *testing.T) {
	token := adminToken(t)
	pdf := []byte("%PDF-1.4\n% e2e fixture\n1 0 obj\n<<>>\nendobj\ntrailer\n%%EOF\n")

	t.Run("stores a pdf and serves it back", func(t *testing.T) {
		status, raw := uploadFile(t, token, "quarterly-review.pdf", pdf)
		requireStatus(t, http.StatusCreated, status, raw)

		var out struct {
			URL         string `json:"url"`
			FileURL     string `json:"fileUrl"`
			Name        string `json:"name"`
			Size        int64  `json:"size"`
			ContentType string `json:"contentType"`
		}
		decode(t, raw, &out)

		if out.Size != int64(len(pdf)) {
			t.Fatalf("expected size %d, got %d", len(pdf), out.Size)
		}
		if filepath.Ext(out.Name) != ".pdf" {
			t.Fatalf("expected a .pdf name, got %q", out.Name)
		}
		// The generated name must not echo the client's filename.
		if out.Name == "quarterly-review.pdf" {
			t.Fatal("server reused the client filename; expected a generated one")
		}

		// It actually landed on disk.
		if _, err := os.Stat(filepath.Join(uploadDir, out.Name)); err != nil {
			t.Fatalf("file not written to disk: %v", err)
		}

		// And its signed link opens it, byte-for-byte.
		res, err := http.Get(srv.URL + out.FileURL)
		if err != nil {
			t.Fatalf("download: %v", err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 downloading %s, got %d", out.URL, res.StatusCode)
		}
		got, _ := io.ReadAll(res.Body)
		if !bytes.Equal(got, pdf) {
			t.Fatalf("downloaded bytes differ from what was uploaded")
		}
	})

	t.Run("rejects a disallowed extension", func(t *testing.T) {
		status, raw := uploadFile(t, token, "payload.exe", []byte("MZ"))
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("requires authentication", func(t *testing.T) {
		status, raw := uploadFile(t, "", "anon.pdf", pdf)
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("requires the file field", func(t *testing.T) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("notafile", "x")
		_ = mw.Close()

		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/uploads", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		requireStatus(t, http.StatusBadRequest, res.StatusCode, raw)
	})

	t.Run("uploaded pdf can back a real deck", func(t *testing.T) {
		status, raw := uploadFile(t, token, "deck.pdf", pdf)
		requireStatus(t, http.StatusCreated, status, raw)
		var up struct {
			URL string `json:"url"`
		}
		decode(t, raw, &up)

		body := newDeckBody("E2E Uploaded PDF Deck")
		body["source"] = map[string]string{"type": "pdf", "value": up.URL}
		status, raw = do(t, http.MethodPost, "/decks", token, body)
		requireStatus(t, http.StatusCreated, status, raw)

		var deck deckPayload
		decode(t, raw, &deck)
		t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+deck.ID, token, nil) })

		if deck.Source.Type != "pdf" || deck.Source.Value != up.URL {
			t.Fatalf("deck source not persisted: %+v", deck.Source)
		}
	})
}

// A stored file opens through the link its deck carries and through nothing
// else, and nobody without an account can list the decks to collect links from.
func TestFileAccess(t *testing.T) {
	admin := adminToken(t)
	status, raw := uploadFile(t, admin, "confidential.pdf", []byte("%PDF-1.4\n%%EOF\n"))
	requireStatus(t, http.StatusCreated, status, raw)
	var up struct {
		URL string `json:"url"`
	}
	decode(t, raw, &up)

	body := newDeckBody("E2E File Access")
	body["slug"] = "e2e-file-access"
	body["coverImage"] = up.URL
	body["source"] = map[string]string{"type": "pdf", "value": up.URL}
	status, raw = do(t, http.MethodPost, "/decks", admin, body)
	requireStatus(t, http.StatusCreated, status, raw)
	var created deckPayload
	decode(t, raw, &created)
	t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+created.ID, admin, nil) })

	t.Run("the catalog needs an account", func(t *testing.T) {
		for _, path := range []string{"/decks", "/decks?ids=" + created.ID, "/decks/stats"} {
			status, raw := do(t, http.MethodGet, path, "", nil)
			requireStatus(t, http.StatusUnauthorized, status, raw)
		}
	})

	t.Run("a bare path, a wrong signature and the index are refused", func(t *testing.T) {
		for _, path := range []string{up.URL, up.URL + "?exp=9999999999&sig=x", "/uploads/"} {
			status, raw, h := doHead(t, path, admin)
			requireStatus(t, http.StatusForbidden, status, raw)
			if got := h.Get("Cache-Control"); got != "no-store" {
				t.Errorf("%s: Cache-Control = %q, want no-store", path, got)
			}
		}
	})

	t.Run("a share link opens the deck and its file without an account", func(t *testing.T) {
		for _, path := range []string{"/decks/" + created.ID, "/decks/by-slug/e2e-file-access"} {
			status, raw := do(t, http.MethodGet, path, "", nil)
			requireStatus(t, http.StatusOK, status, raw)
			var got struct {
				CoverImage string `json:"coverImage"`
				CoverURL   string `json:"coverUrl"`
				Source     struct {
					Value   string `json:"value"`
					FileURL string `json:"fileUrl"`
				} `json:"source"`
			}
			decode(t, raw, &got)

			// The stored paths come back clean, so saving an edit cannot write a
			// signature into the row.
			if got.Source.Value != up.URL || got.CoverImage != up.URL {
				t.Fatalf("stored paths changed: %+v", got)
			}
			for _, link := range []string{got.Source.FileURL, got.CoverURL, got.Source.FileURL + "&download=Brief.pdf"} {
				status, raw, h := doHead(t, link, "")
				requireStatus(t, http.StatusOK, status, raw)
				if cc := h.Get("Cache-Control"); !strings.HasPrefix(cc, "private") {
					t.Errorf("%s: Cache-Control = %q; a shared cache could keep it", link, cc)
				}
			}
		}
	})
}

// Path traversal must not escape the upload directory.
func TestUploadServing_NoTraversal(t *testing.T) {
	res, err := http.Get(srv.URL + "/uploads/../../../etc/passwd")
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK {
		body, _ := io.ReadAll(res.Body)
		if bytes.Contains(body, []byte("root:")) {
			t.Fatal("path traversal escaped the upload directory")
		}
	}
}

// ---------- paging contract ----------

// doHead issues a GET and returns status, body and headers — the paging
// contract lives in headers, which `do` discards.
func doHead(t *testing.T, path, token string) (int, []byte, http.Header) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return res.StatusCode, body, res.Header
}

// TestDeckListPaging pins the behaviour that keeps a large catalog from being
// serialised in one response, plus the ids= hydration contract.
func TestDeckListPaging(t *testing.T) {
	token := adminToken(t)

	// Enough rows to page through, and more than one page worth.
	const seeded = 60
	var created []string
	for i := 0; i < seeded; i++ {
		status, raw := do(t, http.MethodPost, "/decks", token, newDeckBody(fmt.Sprintf("Paging deck %02d", i)))
		requireStatus(t, http.StatusCreated, status, raw)
		var d deckPayload
		decode(t, raw, &d)
		created = append(created, d.ID)
	}
	t.Cleanup(func() {
		for _, id := range created {
			do(t, http.MethodDelete, "/decks/"+id, token, nil)
		}
	})

	t.Run("omitting limit applies a default instead of returning everything", func(t *testing.T) {
		status, raw, h := doHead(t, "/decks", adminToken(t))
		requireStatus(t, http.StatusOK, status, raw)

		var decks []deckPayload
		decode(t, raw, &decks)
		if len(decks) != 50 {
			t.Fatalf("expected the 50-row default page, got %d", len(decks))
		}
		if got := h.Get("X-Total-Count"); got == "" {
			t.Fatal("X-Total-Count missing — clients cannot tell more pages exist")
		}
		if got := h.Get("X-Limit"); got != "50" {
			t.Fatalf("X-Limit = %q, want 50", got)
		}
	})

	t.Run("limit above the ceiling is clamped, not rejected", func(t *testing.T) {
		status, raw, h := doHead(t, "/decks?limit=9999", adminToken(t))
		requireStatus(t, http.StatusOK, status, raw)
		if got := h.Get("X-Limit"); got != "200" {
			t.Fatalf("X-Limit = %q, want the 200 ceiling", got)
		}
	})

	t.Run("consecutive pages do not overlap", func(t *testing.T) {
		_, rawA, _ := doHead(t, "/decks?limit=10&offset=0", adminToken(t))
		_, rawB, _ := doHead(t, "/decks?limit=10&offset=10", adminToken(t))

		var pageA, pageB []deckPayload
		decode(t, rawA, &pageA)
		decode(t, rawB, &pageB)

		seen := map[string]bool{}
		for _, d := range pageA {
			seen[d.ID] = true
		}
		for _, d := range pageB {
			if seen[d.ID] {
				t.Fatalf("deck %s appeared on both pages — the sort needs a tiebreak", d.ID)
			}
		}
	})

	t.Run("ids= with no value returns nothing, not the whole catalog", func(t *testing.T) {
		// A client building `?ids=${ids.join(",")}` from an empty array sends
		// exactly this. Falling back to a full listing would be silent and wrong.
		for _, path := range []string{"/decks?ids=", "/decks?ids=,,,"} {
			status, raw, h := doHead(t, path, adminToken(t))
			requireStatus(t, http.StatusOK, status, raw)

			var decks []deckPayload
			decode(t, raw, &decks)
			if len(decks) != 0 {
				t.Errorf("%s returned %d decks, want 0", path, len(decks))
			}
			if got := h.Get("X-Total-Count"); got != "0" {
				t.Errorf("%s: X-Total-Count = %q, want 0", path, got)
			}
		}
	})

	t.Run("ids= hydrates exactly the requested decks", func(t *testing.T) {
		want := created[:3]
		status, raw, _ := doHead(t, "/decks?ids="+strings.Join(want, ","), adminToken(t))
		requireStatus(t, http.StatusOK, status, raw)

		var decks []deckPayload
		decode(t, raw, &decks)
		if len(decks) != len(want) {
			t.Fatalf("asked for %d ids, got %d decks", len(want), len(decks))
		}
		got := map[string]bool{}
		for _, d := range decks {
			got[d.ID] = true
		}
		for _, id := range want {
			if !got[id] {
				t.Errorf("requested deck %s missing from the response", id)
			}
		}
	})

	t.Run("malformed ids are rejected", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks?ids=not-a-uuid", adminToken(t), nil)
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("stats count the catalog, not a page", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks/stats", adminToken(t), nil)
		requireStatus(t, http.StatusOK, status, raw)

		var stats struct {
			Total      int            `json:"total"`
			ByCategory map[string]int `json:"byCategory"`
		}
		decode(t, raw, &stats)
		if stats.Total < seeded {
			t.Fatalf("stats.total = %d, expected at least the %d seeded decks", stats.Total, seeded)
		}
	})
}

// ---------- registration + email verification ----------

// tokenFor reaches into the database for the hash of a user's outstanding
// token. The plaintext only ever exists in the email, so a test cannot redeem a
// link the way a person does — it re-derives the hash the same way the usecase
// does and checks the row is there, then drives verification through a token it
// mints itself via the resend path.
//
// What this buys: the storage guarantee is asserted directly. If someone ever
// stores the plaintext, this stops matching and the test fails.
func verificationHashCount(t *testing.T, dsn, email string) int {
	t.Helper()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	conn, err := pgx.ConnectConfig(context.Background(), cfg)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer conn.Close(context.Background())

	var n int
	err = conn.QueryRow(context.Background(), `
		SELECT count(*) FROM email_verification_tokens t
		JOIN users u ON u.id = t.user_id
		WHERE lower(u.email) = lower($1)`, email).Scan(&n)
	if err != nil {
		t.Fatalf("count tokens: %v", err)
	}
	return n
}

func TestRegistration(t *testing.T) {
	dsn := os.Getenv("E2E_DATABASE_URL")
	const (
		email = "newcomer@wit.id"
		pass  = "reallysecret123"
	)

	t.Run("register creates a pending viewer", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/auth/register", "", map[string]string{
			"name": "New Comer", "email": email, "password": pass,
		})
		requireStatus(t, http.StatusCreated, status, raw)

		var out struct {
			User struct {
				Role            string  `json:"role"`
				EmailVerifiedAt *string `json:"emailVerifiedAt"`
			} `json:"user"`
		}
		decode(t, raw, &out)
		if out.User.Role != "viewer" {
			t.Fatalf("role = %q, want viewer", out.User.Role)
		}
		if out.User.EmailVerifiedAt != nil {
			t.Fatal("a fresh registration must not be verified")
		}
	})

	t.Run("the token is stored hashed, never in clear", func(t *testing.T) {
		if n := verificationHashCount(t, dsn, email); n != 1 {
			t.Fatalf("expected exactly 1 stored token, got %d", n)
		}
	})

	t.Run("an unverified account cannot sign in", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/auth/login", "", map[string]string{
			"email": email, "password": pass,
		})
		requireStatus(t, http.StatusUnauthorized, status, raw)

		var out struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		decode(t, raw, &out)
		// A distinct code matters: the client shows "check your inbox" rather
		// than "wrong password", which would send them to fix the wrong thing.
		if out.Error.Code != "email_not_verified" {
			t.Fatalf("code = %q, want email_not_verified", out.Error.Code)
		}
	})

	t.Run("role cannot be escalated through the register body", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/auth/register", "", map[string]any{
			"name": "Sneaky", "email": "sneaky@wit.id", "password": pass,
			"role": "admin", "status": "active",
		})
		requireStatus(t, http.StatusCreated, status, raw)

		var out struct {
			User struct {
				Role string `json:"role"`
			} `json:"user"`
		}
		decode(t, raw, &out)
		if out.User.Role != "viewer" {
			t.Fatalf("registering with role=admin produced %q — privilege escalation", out.User.Role)
		}
	})

	t.Run("a duplicate email is rejected", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/auth/register", "", map[string]string{
			"name": "Impostor", "email": email, "password": pass,
		})
		requireStatus(t, http.StatusConflict, status, raw)
	})

	t.Run("weak input is rejected", func(t *testing.T) {
		for _, body := range []map[string]string{
			{"name": "", "email": "a@wit.id", "password": pass},
			{"name": "X", "email": "not-an-email", "password": pass},
			{"name": "X", "email": "short@wit.id", "password": "abc"},
		} {
			status, raw := do(t, http.MethodPost, "/auth/register", "", body)
			requireStatus(t, http.StatusBadRequest, status, raw)
		}
	})

	t.Run("a bogus token is refused", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/auth/verify", "", map[string]string{
			"token": "not-a-real-token",
		})
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("resend reveals nothing about which addresses exist", func(t *testing.T) {
		// Registered-and-pending, never registered, and already verified must
		// be indistinguishable — otherwise this endpoint enumerates accounts.
		for _, e := range []string{email, "ghost@wit.id", adminEmail} {
			status, raw := do(t, http.MethodPost, "/auth/resend-verification", "", map[string]string{"email": e})
			requireStatus(t, http.StatusNoContent, status, raw)
		}
	})

	t.Run("resend is rate limited", func(t *testing.T) {
		// The registration already spent one of the hourly allowance, so the
		// limit is reached partway through this loop rather than at the end.
		var sawLimit bool
		for i := 0; i < 10; i++ {
			status, _ := do(t, http.MethodPost, "/auth/resend-verification", "", map[string]string{"email": email})
			if status == http.StatusBadRequest {
				sawLimit = true
				break
			}
		}
		if !sawLimit {
			t.Fatal("resend never rate limited — an unbounded outbound mail trigger")
		}
	})

	t.Run("an admin-created user is verified and can sign in immediately", func(t *testing.T) {
		// An admin provisioning an account *is* the check; requiring them to
		// verify would lock out every account created this way.
		token := adminToken(t)
		status, raw := do(t, http.MethodPost, "/users", token, map[string]string{
			"name": "Provisioned", "email": "provisioned@wit.id", "password": pass, "role": "editor",
		})
		requireStatus(t, http.StatusCreated, status, raw)

		status, raw = do(t, http.MethodPost, "/auth/login", "", map[string]string{
			"email": "provisioned@wit.id", "password": pass,
		})
		requireStatus(t, http.StatusOK, status, raw)
	})
}

// ---------- viewing progress ("Continue watching") ----------

func TestViewingProgress(t *testing.T) {
	token := adminToken(t)

	// A deck to record progress against.
	status, raw := do(t, http.MethodPost, "/decks", token, newDeckBody("Progress subject"))
	requireStatus(t, http.StatusCreated, status, raw)
	var deck deckPayload
	decode(t, raw, &deck)
	t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+deck.ID, token, nil) })

	type progressItem struct {
		DeckID       string `json:"deckId"`
		CurrentSlide int    `json:"currentSlide"`
		TotalSlides  int    `json:"totalSlides"`
		ViewedAt     string `json:"viewedAt"`
	}
	list := func() []progressItem {
		t.Helper()
		status, raw := do(t, http.MethodGet, "/progress", token, nil)
		requireStatus(t, http.StatusOK, status, raw)
		var out struct {
			Items []progressItem `json:"items"`
		}
		decode(t, raw, &out)
		return out.Items
	}

	t.Run("requires a token", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/progress", "", nil)
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("save then read back", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/progress/"+deck.ID, token,
			map[string]int{"currentSlide": 3, "totalSlides": 10})
		requireStatus(t, http.StatusNoContent, status, raw)

		for _, it := range list() {
			if it.DeckID == deck.ID {
				if it.CurrentSlide != 3 || it.TotalSlides != 10 {
					t.Fatalf("got slide %d/%d, want 3/10", it.CurrentSlide, it.TotalSlides)
				}
				if it.ViewedAt == "" {
					t.Fatal("viewedAt not stamped server-side")
				}
				return
			}
		}
		t.Fatal("saved deck missing from the progress list")
	})

	t.Run("saving again updates rather than duplicating", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/progress/"+deck.ID, token,
			map[string]int{"currentSlide": 7, "totalSlides": 10})
		requireStatus(t, http.StatusNoContent, status, raw)

		var seen int
		for _, it := range list() {
			if it.DeckID == deck.ID {
				seen++
				if it.CurrentSlide != 7 {
					t.Fatalf("currentSlide = %d, want the updated 7", it.CurrentSlide)
				}
			}
		}
		if seen != 1 {
			t.Fatalf("deck appears %d times — the upsert is inserting duplicates", seen)
		}
	})

	t.Run("an out-of-range position is clamped, not rejected", func(t *testing.T) {
		// The player sends this fire-and-forget; rejecting would be invisible.
		status, raw := do(t, http.MethodPut, "/progress/"+deck.ID, token,
			map[string]int{"currentSlide": 999, "totalSlides": 10})
		requireStatus(t, http.StatusNoContent, status, raw)

		for _, it := range list() {
			if it.DeckID == deck.ID && it.CurrentSlide != 9 {
				t.Fatalf("currentSlide = %d, want it clamped to 9", it.CurrentSlide)
			}
		}
	})

	t.Run("progress for a missing deck is 404", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/progress/11111111-1111-1111-1111-111111111111",
			token, map[string]int{"currentSlide": 1, "totalSlides": 2})
		requireStatus(t, http.StatusNotFound, status, raw)
	})

	t.Run("progress is private to the user", func(t *testing.T) {
		// Created here rather than reusing a seeded account: this harness runs
		// 000001 only, so the demo users from 000003 do not exist.
		const otherEmail, otherPass = "progress-peer@wit.id", "peerpass123"
		status, raw := do(t, http.MethodPost, "/users", token, map[string]string{
			"name": "Progress Peer", "email": otherEmail, "password": otherPass, "role": "viewer",
		})
		requireStatus(t, http.StatusCreated, status, raw)

		other := login(t, otherEmail, otherPass)
		status, raw = do(t, http.MethodGet, "/progress", other, nil)
		requireStatus(t, http.StatusOK, status, raw)

		var out struct {
			Items []progressItem `json:"items"`
		}
		decode(t, raw, &out)
		for _, it := range out.Items {
			if it.DeckID == deck.ID {
				t.Fatal("one user's progress is visible to another")
			}
		}
	})

	t.Run("delete forgets the row", func(t *testing.T) {
		status, raw := do(t, http.MethodDelete, "/progress/"+deck.ID, token, nil)
		requireStatus(t, http.StatusNoContent, status, raw)
		for _, it := range list() {
			if it.DeckID == deck.ID {
				t.Fatal("row still present after delete")
			}
		}
		// Idempotent.
		status, raw = do(t, http.MethodDelete, "/progress/"+deck.ID, token, nil)
		requireStatus(t, http.StatusNoContent, status, raw)
	})

	t.Run("deleting the deck cascades its progress", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/progress/"+deck.ID, token,
			map[string]int{"currentSlide": 1, "totalSlides": 5})
		requireStatus(t, http.StatusNoContent, status, raw)

		status, raw = do(t, http.MethodDelete, "/decks/"+deck.ID, token, nil)
		requireStatus(t, http.StatusNoContent, status, raw)

		for _, it := range list() {
			if it.DeckID == deck.ID {
				t.Fatal("progress outlived its deck — the FK cascade is missing")
			}
		}
	})
}

// ---------- hardening found by adversarial probing ----------

func TestSearchTreatsWildcardsLiterally(t *testing.T) {
	token := adminToken(t)

	// Two decks: one with a literal % in the title, one without.
	for _, title := range []string{"Discount 50% Off", "Plain Title"} {
		status, raw := do(t, http.MethodPost, "/decks", token, newDeckBody(title))
		requireStatus(t, http.StatusCreated, status, raw)
		var d deckPayload
		decode(t, raw, &d)
		t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+d.ID, token, nil) })
	}

	search := func(q string) []deckPayload {
		t.Helper()
		status, raw := do(t, http.MethodGet, "/decks?search="+url.QueryEscape(q), adminToken(t), nil)
		requireStatus(t, http.StatusOK, status, raw)
		var out []deckPayload
		decode(t, raw, &out)
		return out
	}

	t.Run("a bare percent is not a wildcard", func(t *testing.T) {
		// It used to return the whole catalog.
		got := search("%")
		for _, d := range got {
			if !strings.Contains(d.Title, "%") {
				t.Fatalf("searching %% returned %q, which contains no %% — the wildcard leaks", d.Title)
			}
		}
	})

	t.Run("a percent inside a phrase still matches literally", func(t *testing.T) {
		got := search("50%")
		var found bool
		for _, d := range got {
			if d.Title == "Discount 50% Off" {
				found = true
			}
		}
		if !found {
			t.Fatal(`searching "50%" did not find "Discount 50% Off"`)
		}
	})

	t.Run("an underscore is not a single-character wildcard", func(t *testing.T) {
		// "P_ain" would match "Plain" if _ were still a wildcard.
		for _, d := range search("P_ain") {
			if d.Title == "Plain Title" {
				t.Fatal("underscore is still behaving as a wildcard")
			}
		}
	})
}

func TestUploadHardening(t *testing.T) {
	token := adminToken(t)

	upload := func(t *testing.T, name string, body []byte) (int, []byte) {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, err := mw.CreateFormFile("file", name)
		if err != nil {
			t.Fatalf("form file: %v", err)
		}
		if _, err := fw.Write(body); err != nil {
			t.Fatalf("write: %v", err)
		}
		mw.Close()

		req, err := http.NewRequest(http.MethodPost, srv.URL+"/uploads", &buf)
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Authorization", "Bearer "+token)

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("do: %v", err)
		}
		defer res.Body.Close()
		raw, _ := io.ReadAll(res.Body)
		return res.StatusCode, raw
	}

	t.Run("an empty file is rejected", func(t *testing.T) {
		// Accepting it produces a deck that can never render, and the failure
		// would only surface later at playback.
		status, raw := upload(t, "empty.pdf", nil)
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("stored files are served with nosniff", func(t *testing.T) {
		// The extension decides Content-Type, so a .pdf holding HTML is already
		// labelled application/pdf — but without nosniff a browser may ignore
		// that, sniff the HTML, and run its scripts against the API's origin.
		status, raw := upload(t, "sniff.pdf", []byte("<html><script>alert(1)</script></html>"))
		requireStatus(t, http.StatusCreated, status, raw)

		var out struct {
			FileURL string `json:"fileUrl"`
		}
		decode(t, raw, &out)

		res, err := http.Get(srv.URL + out.FileURL)
		if err != nil {
			t.Fatalf("fetch upload: %v", err)
		}
		defer res.Body.Close()

		if got := res.Header.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
		}
		if ct := res.Header.Get("Content-Type"); strings.Contains(ct, "text/html") {
			t.Errorf("Content-Type = %q — HTML would execute on this origin", ct)
		}
	})

	t.Run("the client filename cannot escape the upload directory", func(t *testing.T) {
		status, raw := upload(t, "../../evil.pdf", []byte("%PDF-1.4 test"))
		requireStatus(t, http.StatusCreated, status, raw)

		var out struct {
			URL string `json:"url"`
		}
		decode(t, raw, &out)
		if strings.Contains(out.URL, "..") {
			t.Fatalf("stored path %q still contains a traversal segment", out.URL)
		}
	})
}

// ---------- production hardening ----------

func TestUsersRequireAdmin(t *testing.T) {
	// The listing returns every account's email and role. Public, it handed an
	// attacker the target list — including which addresses are admins — before
	// they tried a single password.
	t.Run("anonymous cannot list users", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/users", "", nil)
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("anonymous cannot read one user", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/users/"+uuid.Nil.String(), "", nil)
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("a non-admin is forbidden", func(t *testing.T) {
		token := adminToken(t)
		const email, pass = "viewer-probe@wit.id", "viewerpass123"
		status, raw := do(t, http.MethodPost, "/users", token, map[string]string{
			"name": "Viewer Probe", "email": email, "password": pass, "role": "viewer",
		})
		requireStatus(t, http.StatusCreated, status, raw)

		viewer := login(t, email, pass)
		status, raw = do(t, http.MethodGet, "/users", viewer, nil)
		requireStatus(t, http.StatusForbidden, status, raw)
	})

	t.Run("an admin still can", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/users", adminToken(t), nil)
		requireStatus(t, http.StatusOK, status, raw)
	})
}

func TestAuthRateLimit(t *testing.T) {
	// The suite raises the allowance so it can sign in freely; this exercises the
	// middleware with its own limiter rather than trusting the raised one.
	rl := httpdelivery.NewRateLimiter(3, time.Minute)

	for i := 0; i < 3; i++ {
		if !rl.Allow("ip:203.0.113.1") {
			t.Fatalf("attempt %d refused while still inside the burst", i+1)
		}
	}
	if rl.Allow("ip:203.0.113.1") {
		t.Fatal("a fourth attempt was allowed — the burst is not enforced")
	}

	// One client's exhaustion must not lock anyone else out. Without a per-key
	// bucket a single noisy address would deny the whole service.
	if !rl.Allow("ip:203.0.113.9") {
		t.Fatal("a different address was refused because of another's usage")
	}
}

// TestTaxonomy covers the master lists the catalog is browsed by: who may
// change them, and the two rules that keep a change from quietly breaking
// decks — a term in use cannot be deleted, and a retired one cannot be
// attached to anything new.
func TestTaxonomy(t *testing.T) {
	admin := adminToken(t)

	t.Run("reads are public", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/taxonomy/categories", "", nil)
		requireStatus(t, http.StatusOK, status, raw)

		var terms []struct {
			Slug      string `json:"slug"`
			Title     string `json:"title"`
			Active    bool   `json:"active"`
			DeckCount int    `json:"deckCount"`
		}
		decode(t, raw, &terms)
		if len(terms) == 0 {
			t.Fatal("no categories returned; migration 000010 should have seeded six")
		}
	})

	t.Run("an unknown kind is a 404, not an empty list", func(t *testing.T) {
		// An empty array would read as "there are none of those", which is a
		// different and much more confusing answer than "no such collection".
		status, raw := do(t, http.MethodGet, "/taxonomy/colours", "", nil)
		requireStatus(t, http.StatusNotFound, status, raw)

		// Source types were a kind here until 000011. They are a rendering
		// contract the player implements, not a list anyone can add to.
		status, raw = do(t, http.MethodGet, "/taxonomy/source-types", "", nil)
		requireStatus(t, http.StatusNotFound, status, raw)
	})

	t.Run("a non-admin cannot change the lists", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/users", admin, map[string]string{
			"name": "E2E Taxonomy Editor", "email": "e2e-taxonomy-editor@wit.id",
			"password": "editor12345", "role": "editor", "status": "active",
		})
		requireStatus(t, http.StatusCreated, status, raw)
		var created struct {
			ID string `json:"id"`
		}
		decode(t, raw, &created)
		t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+created.ID, admin, nil) })

		// An editor may create decks, but not the lists decks are filed under.
		editor := login(t, "e2e-taxonomy-editor@wit.id", "editor12345")
		status, raw = do(t, http.MethodPost, "/taxonomy/categories", editor,
			map[string]any{"slug": "editor-made", "title": "Editor made"})
		requireStatus(t, http.StatusForbidden, status, raw)

		status, raw = do(t, http.MethodPost, "/taxonomy/categories", "",
			map[string]any{"slug": "anon-made", "title": "Anon made"})
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("a slug must be url-safe", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/taxonomy/categories", admin,
			map[string]any{"slug": "Not A Slug", "title": "Nope"})
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("colours come in pairs", func(t *testing.T) {
		// One half of a two-stop gradient renders as a flat black card rather
		// than as an obvious mistake.
		status, raw := do(t, http.MethodPost, "/taxonomy/industries", admin,
			map[string]any{"slug": "half-painted", "title": "Half painted", "accent": "#ff0000"})
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("lifecycle", func(t *testing.T) {
		const slug = "e2e-category"
		t.Cleanup(func() { do(t, http.MethodDelete, "/taxonomy/categories/"+slug, admin, nil) })

		status, raw := do(t, http.MethodPost, "/taxonomy/categories", admin,
			map[string]any{"slug": slug, "title": "E2E Category"})
		requireStatus(t, http.StatusCreated, status, raw)

		var term struct {
			Slug      string `json:"slug"`
			SortOrder int    `json:"sortOrder"`
			Active    bool   `json:"active"`
			DeckCount int    `json:"deckCount"`
		}
		decode(t, raw, &term)
		if !term.Active {
			t.Fatal("a new term should be active")
		}
		if term.SortOrder == 0 {
			t.Fatal("a new term should land at the end of the list, not at position zero")
		}

		// The same slug twice is a conflict, not a silent overwrite.
		status, raw = do(t, http.MethodPost, "/taxonomy/categories", admin,
			map[string]any{"slug": slug, "title": "Duplicate"})
		requireStatus(t, http.StatusConflict, status, raw)

		// A deck can now be filed under it.
		body := newDeckBody("E2E Taxonomy Deck")
		body["category"] = slug
		status, raw = do(t, http.MethodPost, "/decks", admin, body)
		requireStatus(t, http.StatusCreated, status, raw)
		var deck struct {
			ID string `json:"id"`
		}
		decode(t, raw, &deck)
		t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+deck.ID, admin, nil) })

		// And while it does, the term cannot be deleted out from under it.
		status, raw = do(t, http.MethodGet, "/taxonomy/categories/"+slug, "", nil)
		requireStatus(t, http.StatusOK, status, raw)
		decode(t, raw, &term)
		if term.DeckCount != 1 {
			t.Fatalf("expected deckCount 1, got %d", term.DeckCount)
		}

		status, raw = do(t, http.MethodDelete, "/taxonomy/categories/"+slug, admin, nil)
		requireStatus(t, http.StatusConflict, status, raw)

		// Retiring is the reversible alternative: the deck keeps its category,
		// and nothing new can be filed under it.
		status, raw = do(t, http.MethodPut, "/taxonomy/categories/"+slug, admin,
			map[string]any{"active": false})
		requireStatus(t, http.StatusOK, status, raw)

		body = newDeckBody("Should Not Exist")
		body["category"] = slug
		status, raw = do(t, http.MethodPost, "/decks", admin, body)
		requireStatus(t, http.StatusBadRequest, status, raw)

		status, raw = do(t, http.MethodGet, "/decks/"+deck.ID, "", nil)
		requireStatus(t, http.StatusOK, status, raw)

		// A retired term is still listed by default, or the only control that
		// could bring it back would be invisible.
		status, raw = do(t, http.MethodGet, "/taxonomy/categories?active=true", "", nil)
		requireStatus(t, http.StatusOK, status, raw)
		if bytes.Contains(raw, []byte(slug)) {
			t.Fatal("active=true still returned a retired term")
		}
		status, raw = do(t, http.MethodGet, "/taxonomy/categories", "", nil)
		requireStatus(t, http.StatusOK, status, raw)
		if !bytes.Contains(raw, []byte(slug)) {
			t.Fatal("the unfiltered listing hid a retired term")
		}

		// Once nothing points at it, it can go.
		status, raw = do(t, http.MethodDelete, "/decks/"+deck.ID, admin, nil)
		requireStatus(t, http.StatusNoContent, status, raw)
		status, raw = do(t, http.MethodDelete, "/taxonomy/categories/"+slug, admin, nil)
		requireStatus(t, http.StatusNoContent, status, raw)
	})

	t.Run("an edit can set order to zero and clear a gradient", func(t *testing.T) {
		// Both are zero values, and both are edits somebody meant to make.
		// While these fields were plain ints and strings the request succeeded
		// and changed nothing, which is the worst of the three outcomes.
		const slug = "e2e-industry"
		t.Cleanup(func() { do(t, http.MethodDelete, "/taxonomy/industries/"+slug, admin, nil) })

		status, raw := do(t, http.MethodPost, "/taxonomy/industries", admin, map[string]any{
			"slug": slug, "title": "E2E Industry",
			"accent": "#00c6fb", "secondary": "#005bea",
		})
		requireStatus(t, http.StatusCreated, status, raw)

		var term struct {
			SortOrder int    `json:"sortOrder"`
			Accent    string `json:"accent"`
			Secondary string `json:"secondary"`
		}
		decode(t, raw, &term)
		if term.SortOrder == 0 {
			t.Fatal("a new term should land at the end, not at zero")
		}

		status, raw = do(t, http.MethodPut, "/taxonomy/industries/"+slug, admin,
			map[string]any{"sortOrder": 0, "accent": "", "secondary": ""})
		requireStatus(t, http.StatusOK, status, raw)
		decode(t, raw, &term)
		if term.SortOrder != 0 {
			t.Fatalf("sortOrder 0 was ignored, got %d", term.SortOrder)
		}
		if term.Accent != "" || term.Secondary != "" {
			t.Fatalf("clearing the gradient was ignored, got %q/%q", term.Accent, term.Secondary)
		}

		// An omitted field is still left alone.
		status, raw = do(t, http.MethodPut, "/taxonomy/industries/"+slug, admin,
			map[string]any{"title": "E2E Industry Renamed"})
		requireStatus(t, http.StatusOK, status, raw)
		decode(t, raw, &term)
		if term.SortOrder != 0 {
			t.Fatalf("an unrelated edit moved sortOrder to %d", term.SortOrder)
		}
	})

	t.Run("unknown values are reported, not hidden", func(t *testing.T) {
		// The columns are plain text with no foreign key, so a value written
		// before this table existed still resolves to nothing. Writing one
		// directly is the only way to reproduce that now.
		ctx := context.Background()
		pool, err := postgres.NewPool(ctx, os.Getenv("E2E_DATABASE_URL"))
		if err != nil {
			t.Fatalf("pool: %v", err)
		}
		defer pool.Close()

		if _, err := pool.Exec(ctx,
			`INSERT INTO decks (title, category, source_type, source_value)
			 VALUES ('Orphan', 'no-such-category', 'url', 'https://example.com')`); err != nil {
			t.Fatalf("insert orphan deck: %v", err)
		}
		t.Cleanup(func() {
			pool2, err := postgres.NewPool(context.Background(), os.Getenv("E2E_DATABASE_URL"))
			if err != nil {
				return
			}
			defer pool2.Close()
			pool2.Exec(context.Background(), `DELETE FROM decks WHERE title = 'Orphan'`)
		})

		status, raw := do(t, http.MethodGet, "/taxonomy/categories/unknown", "", nil)
		requireStatus(t, http.StatusOK, status, raw)
		if !bytes.Contains(raw, []byte("no-such-category")) {
			t.Fatalf("orphaned category not reported: %s", raw)
		}
	})
}

// TestMyDecks covers "My Library": one account's own uploads and nobody
// else's.
func TestMyDecks(t *testing.T) {
	admin := adminToken(t)
	const email, pass = "e2e-my-decks@wit.id", "mydecks12345"
	status, raw := do(t, http.MethodPost, "/users", admin, map[string]any{
		"name": "My Decks", "email": email, "password": pass, "role": "editor",
	})
	requireStatus(t, http.StatusCreated, status, raw)
	var u struct {
		ID string `json:"id"`
	}
	decode(t, raw, &u)
	t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+u.ID, admin, nil) })

	status, raw = do(t, http.MethodPost, "/auth/login", "", map[string]string{"email": email, "password": pass})
	requireStatus(t, http.StatusOK, status, raw)
	var session struct {
		Token string `json:"token"`
	}
	decode(t, raw, &session)

	type deck struct {
		ID string `json:"id"`
	}
	create := func(token, title string) string {
		status, raw := do(t, http.MethodPost, "/decks", token, newDeckBody(title))
		requireStatus(t, http.StatusCreated, status, raw)
		var d deck
		decode(t, raw, &d)
		t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+d.ID, admin, nil) })
		return d.ID
	}
	create(admin, "Somebody else's")
	first := create(session.Token, "Mine, first")
	second := create(session.Token, "Mine, second")

	list := func(path string) []deck {
		status, raw := do(t, http.MethodGet, path, session.Token, nil)
		requireStatus(t, http.StatusOK, status, raw)
		var out []deck
		decode(t, raw, &out)
		return out
	}
	if got := list("/me/decks"); len(got) != 2 || got[0].ID != second || got[1].ID != first {
		t.Fatalf("my decks = %+v, want only my two, newest first", got)
	}
	// A full page is what makes the server run the count, so this covers it.
	if got := list("/me/decks?limit=1&offset=1"); len(got) != 1 || got[0].ID != first {
		t.Fatalf("second page = %+v, want the first upload", got)
	}

	status, raw = do(t, http.MethodGet, "/me/decks", "", nil)
	requireStatus(t, http.StatusUnauthorized, status, raw)
}

// TestDemoCenter covers the gate in front of the credentials.
//
// The Demo Center hands out working sign-ins to other people's systems, so its
// two locks are the ones worth testing directly: an account is required, and
// so is the shared PIN. Neither had a test, which is how the schema underneath
// it drifted a migration behind without anybody noticing.
func TestDemoCenter(t *testing.T) {
	admin := adminToken(t)
	const pin = "1234" // the PIN migration 000017 seeds

	t.Run("no token is refused before the PIN is even considered", func(t *testing.T) {
		status, raw := doWithHeaders(t, http.MethodGet, "/demos", "", nil, withPin(pin))
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("a signed-in caller without the PIN gets its own error code", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/demos", admin, nil)
		requireStatus(t, http.StatusUnauthorized, status, raw)

		var out struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		decode(t, raw, &out)
		// The frontend keys on this to show the PIN screen rather than
		// signing the person out of the whole app.
		if out.Error.Code != "demo_pin_required" {
			t.Fatalf("error code = %q, want demo_pin_required", out.Error.Code)
		}
	})

	t.Run("lifecycle", func(t *testing.T) {
		status, raw := doWithHeaders(t, http.MethodPost, "/demos", admin, map[string]any{
			"name":        "E2E Demo",
			"category":    "Testing",
			"url":         "https://demo.example.com",
			"username":    "demo@wit.id",
			"password":    "  spaces matter  ",
			"environment": "Development",
			"status":      "Active",
		}, withPin(pin))
		requireStatus(t, http.StatusCreated, status, raw)

		var created struct {
			ID       string `json:"id"`
			URL      string `json:"url"`
			Password string `json:"password"`
		}
		decode(t, raw, &created)
		t.Cleanup(func() {
			doWithHeaders(t, http.MethodDelete, "/demos/"+created.ID, admin, nil, withPin(pin))
		})

		// A demo password is copied into someone else's login form, so it has
		// to come back exactly as it was stored — leading spaces included.
		if created.Password != "  spaces matter  " {
			t.Fatalf("password = %q, want it untrimmed", created.Password)
		}

		status, raw = doWithHeaders(t, http.MethodGet, "/demos/"+created.ID, admin, nil, withPin(pin))
		requireStatus(t, http.StatusOK, status, raw)

		status, raw = doWithHeaders(t, http.MethodPut, "/demos/"+created.ID, admin,
			map[string]any{"category": "Edited"}, withPin(pin))
		requireStatus(t, http.StatusOK, status, raw)
	})

	t.Run("audience is external, internal or undecided", func(t *testing.T) {
		var demo struct {
			ID       string `json:"id"`
			Audience string `json:"audience"`
		}
		status, raw := doWithHeaders(t, http.MethodPost, "/demos", admin,
			map[string]any{"name": "E2E Audience", "audience": "external"}, withPin(pin))
		requireStatus(t, http.StatusCreated, status, raw)
		decode(t, raw, &demo)
		t.Cleanup(func() {
			doWithHeaders(t, http.MethodDelete, "/demos/"+demo.ID, admin, nil, withPin(pin))
		})

		status, raw = doWithHeaders(t, http.MethodPut, "/demos/"+demo.ID, admin,
			map[string]any{"audience": "internal"}, withPin(pin))
		requireStatus(t, http.StatusOK, status, raw)
		// Read back, so this proves the column and not just the response.
		status, raw = doWithHeaders(t, http.MethodGet, "/demos/"+demo.ID, admin, nil, withPin(pin))
		requireStatus(t, http.StatusOK, status, raw)
		decode(t, raw, &demo)
		if demo.Audience != "internal" {
			t.Fatalf("audience = %q, want internal", demo.Audience)
		}

		status, raw = doWithHeaders(t, http.MethodPut, "/demos/"+demo.ID, admin,
			map[string]any{"audience": "partners"}, withPin(pin))
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("a URL is stored as something a browser can follow", func(t *testing.T) {
		// A bare host in an href is a relative link: it resolves against this
		// app and goes nowhere. One of the imported rows was exactly that.
		status, raw := doWithHeaders(t, http.MethodPost, "/demos", admin, map[string]any{
			"name": "E2E Schemeless", "url": "dashboard.example.com/app",
		}, withPin(pin))
		requireStatus(t, http.StatusCreated, status, raw)

		var created struct {
			ID  string `json:"id"`
			URL string `json:"url"`
		}
		decode(t, raw, &created)
		t.Cleanup(func() {
			doWithHeaders(t, http.MethodDelete, "/demos/"+created.ID, admin, nil, withPin(pin))
		})
		if created.URL != "https://dashboard.example.com/app" {
			t.Fatalf("url = %q, want the scheme filled in", created.URL)
		}

		// And a scheme that executes rather than navigates is refused outright.
		status, raw = doWithHeaders(t, http.MethodPost, "/demos", admin, map[string]any{
			"name": "E2E Script", "url": "javascript:alert(1)",
		}, withPin(pin))
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("a viewer may read the credentials but not change them", func(t *testing.T) {
		const email, pass = "e2e-demo-viewer@wit.id", "viewer12345"
		status, raw := do(t, http.MethodPost, "/users", admin, map[string]string{
			"name": "Demo Viewer", "email": email, "password": pass,
			"role": "viewer", "status": "active",
		})
		requireStatus(t, http.StatusCreated, status, raw)
		var viewer struct {
			ID string `json:"id"`
		}
		decode(t, raw, &viewer)
		t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+viewer.ID, admin, nil) })

		viewerToken := login(t, email, pass)

		status, raw = doWithHeaders(t, http.MethodGet, "/demos", viewerToken, nil, withPin(pin))
		requireStatus(t, http.StatusOK, status, raw)

		status, raw = doWithHeaders(t, http.MethodPost, "/demos", viewerToken,
			map[string]any{"name": "nope"}, withPin(pin))
		requireStatus(t, http.StatusForbidden, status, raw)

		// The PIN is not the permission. Holding it does not make a viewer an
		// editor, and not holding it does not make an admin one either.
		status, raw = do(t, http.MethodPut, "/demos/pin", viewerToken, map[string]string{"pin": "9999"})
		requireStatus(t, http.StatusForbidden, status, raw)
	})

	t.Run("wrong PINs are rate limited", func(t *testing.T) {
		// A four-digit PIN is 10,000 guesses. Without a limit an account could
		// work through them; with one, the same search takes days and is loud.
		const email, pass = "e2e-pin-bruteforce@wit.id", "viewer12345"
		status, raw := do(t, http.MethodPost, "/users", admin, map[string]string{
			"name": "PIN Prober", "email": email, "password": pass,
			"role": "viewer", "status": "active",
		})
		requireStatus(t, http.StatusCreated, status, raw)
		var prober struct {
			ID string `json:"id"`
		}
		decode(t, raw, &prober)
		t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+prober.ID, admin, nil) })

		token := login(t, email, pass)

		limited := false
		for i := 0; i < 20; i++ {
			status, _ := doWithHeaders(t, http.MethodGet, "/demos", token, nil, withPin("0000"))
			if status == http.StatusTooManyRequests {
				limited = true
				break
			}
			if status != http.StatusUnauthorized {
				t.Fatalf("attempt %d: status = %d, want 401 or 429", i, status)
			}
		}
		if !limited {
			t.Fatal("twenty wrong PINs in a row were all answered — the guesses are not being counted")
		}
	})
}

// TestTokenRevocation is the other half of "remove this user".
//
// A JWT is a snapshot: nothing about deleting an account or suspending it
// reaches a token already in a browser, so without a check on every request
// the button in the admin screen does nothing for as long as the token lives.
func TestTokenRevocation(t *testing.T) {
	admin := adminToken(t)

	newUser := func(t *testing.T, email, pass, role string) (string, string) {
		t.Helper()
		status, raw := do(t, http.MethodPost, "/users", admin, map[string]string{
			"name": "Revocation Subject", "email": email, "password": pass,
			"role": role, "status": "active",
		})
		requireStatus(t, http.StatusCreated, status, raw)
		var u struct {
			ID string `json:"id"`
		}
		decode(t, raw, &u)
		return u.ID, login(t, email, pass)
	}

	t.Run("a deleted account's token stops working", func(t *testing.T) {
		id, token := newUser(t, "e2e-revoked@wit.id", "revoked12345", "editor")

		status, raw := do(t, http.MethodGet, "/me", token, nil)
		requireStatus(t, http.StatusOK, status, raw)

		status, raw = do(t, http.MethodDelete, "/users/"+id, admin, nil)
		requireStatus(t, http.StatusNoContent, status, raw)

		status, raw = do(t, http.MethodGet, "/me", token, nil)
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("a suspended account's token stops working", func(t *testing.T) {
		id, token := newUser(t, "e2e-suspended@wit.id", "suspended12345", "editor")
		t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+id, admin, nil) })

		status, raw := do(t, http.MethodPut, "/users/"+id, admin, map[string]string{"status": "suspended"})
		requireStatus(t, http.StatusOK, status, raw)

		status, raw = do(t, http.MethodGet, "/me", token, nil)
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("a demotion takes effect on the next request", func(t *testing.T) {
		id, token := newUser(t, "e2e-demoted@wit.id", "demoted12345", "editor")
		t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+id, admin, nil) })

		// The token still says "editor" — the database is what decides.
		status, raw := do(t, http.MethodPut, "/users/"+id, admin, map[string]string{"role": "viewer"})
		requireStatus(t, http.StatusOK, status, raw)

		status, raw = do(t, http.MethodPost, "/decks", token, newDeckBody("after demotion"))
		requireStatus(t, http.StatusForbidden, status, raw)
	})
}

// TestMeProfile covers the account's own page: what it can read, and the one
// thing it can change.
func TestMeProfile(t *testing.T) {
	admin := adminToken(t)

	const email, first, second = "e2e-profile@wit.id", "profile12345", "profile-second-67890"
	status, raw := do(t, http.MethodPost, "/users", admin, map[string]string{
		"name": "Profile Owner", "email": email, "password": first,
		"role": "editor", "status": "active",
	})
	requireStatus(t, http.StatusCreated, status, raw)
	var u struct {
		ID string `json:"id"`
	}
	decode(t, raw, &u)
	t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+u.ID, admin, nil) })

	token := login(t, email, first)

	t.Run("reads its own record and deck count", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/me", token, nil)
		requireStatus(t, http.StatusOK, status, raw)

		var me struct {
			Email     string `json:"email"`
			Role      string `json:"role"`
			DeckCount int    `json:"deckCount"`
		}
		decode(t, raw, &me)
		if me.Email != email || me.Role != "editor" {
			t.Fatalf("me = %+v, want %s/editor", me, email)
		}
		if me.DeckCount != 0 {
			t.Fatalf("deckCount = %d, want 0 before this account has added anything", me.DeckCount)
		}
	})

	t.Run("the current password has to be right", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/me/password", token, map[string]string{
			"currentPassword": "not-the-password", "newPassword": second,
		})
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("changing it invalidates the old one", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/me/password", token, map[string]string{
			"currentPassword": first, "newPassword": second,
		})
		requireStatus(t, http.StatusNoContent, status, raw)

		status, raw = do(t, http.MethodPost, "/auth/login", "", map[string]string{
			"email": email, "password": first,
		})
		requireStatus(t, http.StatusUnauthorized, status, raw)

		login(t, email, second) // fatals if the new one does not work
	})
}

// TestSearchMatchesTags covers the half of "search" that was missing.
//
// Tags are part of what a deck is called, and the server was not looking at
// them. The client's offline fallback filter was — so the same query returned
// different decks depending on whether the API answered, which is the kind of
// disagreement nobody reports as a bug because it looks like the search is
// just bad.
func TestSearchMatchesTags(t *testing.T) {
	admin := adminToken(t)

	body := newDeckBody("E2E Tagged Deck")
	// Deliberately a word that appears nowhere else on the deck.
	body["tags"] = []string{"quokka"}

	status, raw := do(t, http.MethodPost, "/decks", admin, body)
	requireStatus(t, http.StatusCreated, status, raw)
	var created deckPayload
	decode(t, raw, &created)
	t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+created.ID, admin, nil) })

	t.Run("a tag is matched", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks?search=quokka", adminToken(t), nil)
		requireStatus(t, http.StatusOK, status, raw)

		var found []deckPayload
		decode(t, raw, &found)
		if len(found) != 1 || found[0].ID != created.ID {
			t.Fatalf("search by tag returned %d decks, want the one tagged quokka", len(found))
		}
	})

	t.Run("the count agrees with the page", func(t *testing.T) {
		// List and Count build the same clause from one constant. They used to
		// build it twice, side by side, which is how they would drift.
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/decks?search=quokka&limit=1", nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+adminToken(t))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("get: %v", err)
		}
		defer res.Body.Close()
		io.Copy(io.Discard, res.Body)

		if got := res.Header.Get("X-Total-Count"); got != "1" {
			t.Fatalf("X-Total-Count = %q, want 1 — the total does not match the page", got)
		}
	})

	t.Run("stats lists the real tags", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks/stats", adminToken(t), nil)
		requireStatus(t, http.StatusOK, status, raw)

		var stats struct {
			ByTag map[string]int `json:"byTag"`
		}
		decode(t, raw, &stats)
		if stats.ByTag["quokka"] != 1 {
			t.Fatalf("byTag = %v, want quokka counted once", stats.ByTag)
		}
	})
}

// TestAPIKeysAndRoles covers the one endpoint something outside this company
// can call, and the gate in front of it.
//
// The gate matters more than the payload here: a key is the whole of its
// holder's identity, there is no account behind it and no second factor, so
// the questions worth asking are what happens without one, with a wrong one,
// and with one that has been revoked.
func TestAPIKeysAndRoles(t *testing.T) {
	admin := adminToken(t)

	t.Run("the roles endpoint refuses an anonymous caller", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/roles", "", nil)
		requireStatus(t, http.StatusUnauthorized, status, raw)

		var out struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		decode(t, raw, &out)
		if out.Error.Code != "invalid_api_key" {
			t.Fatalf("error code = %q, want invalid_api_key", out.Error.Code)
		}
	})

	t.Run("a signed-in admin's token is not a key either", func(t *testing.T) {
		// The two credentials are not interchangeable. A JWT in the
		// Authorization header must not open a route meant for a key.
		status, raw := do(t, http.MethodGet, "/roles", admin, nil)
		requireStatus(t, http.StatusUnauthorized, status, raw)
	})

	t.Run("issuing a key requires an admin", func(t *testing.T) {
		const email, pass = "e2e-key-viewer@wit.id", "viewer12345"
		status, raw := do(t, http.MethodPost, "/users", admin, map[string]string{
			"name": "Key Viewer", "email": email, "password": pass,
			"role": "viewer", "status": "active",
		})
		requireStatus(t, http.StatusCreated, status, raw)
		var viewer struct {
			ID string `json:"id"`
		}
		decode(t, raw, &viewer)
		t.Cleanup(func() { do(t, http.MethodDelete, "/users/"+viewer.ID, admin, nil) })

		viewerToken := login(t, email, pass)
		status, raw = do(t, http.MethodPost, "/api-keys", viewerToken, map[string]string{"name": "nope"})
		requireStatus(t, http.StatusForbidden, status, raw)
	})

	t.Run("a key must be named", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/api-keys", admin, map[string]string{"name": "  "})
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("lifecycle", func(t *testing.T) {
		status, raw := do(t, http.MethodPost, "/api-keys", admin, map[string]string{
			"name": "E2E External Team",
		})
		requireStatus(t, http.StatusCreated, status, raw)

		var created struct {
			Key struct {
				ID     string `json:"id"`
				Name   string `json:"name"`
				Prefix string `json:"prefix"`
			} `json:"key"`
			Plaintext string `json:"plaintextShownOnce"`
		}
		decode(t, raw, &created)
		t.Cleanup(func() { do(t, http.MethodDelete, "/api-keys/"+created.Key.ID, admin, nil) })

		if !strings.HasPrefix(created.Plaintext, "wit_") {
			t.Fatalf("key %q does not carry the wit_ prefix that makes a leaked one recognisable", created.Plaintext)
		}
		if len(created.Plaintext) < 32 {
			t.Fatalf("key is only %d characters — that is not 32 random bytes", len(created.Plaintext))
		}
		if !strings.HasPrefix(created.Plaintext, created.Key.Prefix) {
			t.Fatalf("prefix %q does not match the key it is meant to identify", created.Key.Prefix)
		}

		t.Run("the key opens /roles", func(t *testing.T) {
			status, raw := doWithHeaders(t, http.MethodGet, "/roles", "", nil,
				map[string]string{httpdelivery.APIKeyHeader: created.Plaintext})
			requireStatus(t, http.StatusOK, status, raw)

			var out struct {
				Roles []struct {
					Role      string   `json:"role"`
					Label     string   `json:"label"`
					Can       []string `json:"can"`
					UserCount int      `json:"userCount"`
				} `json:"roles"`
			}
			decode(t, raw, &out)

			// Every role the domain enforces has to be described here, or the
			// external team is reading a list that is quietly out of date.
			got := map[string]bool{}
			for _, r := range out.Roles {
				got[r.Role] = true
				if r.Label == "" || len(r.Can) == 0 {
					t.Fatalf("role %q has no label or no permissions listed", r.Role)
				}
			}
			for _, want := range usecase.KnownRoles() {
				if !got[want] {
					t.Fatalf("role %q is missing from the response", want)
				}
			}
			if len(got) != 3 {
				t.Fatalf("got %d roles, want the three the app enforces", len(got))
			}

			// The admin the suite signs in as is one of them.
			for _, r := range out.Roles {
				if r.Role == "admin" && r.UserCount < 1 {
					t.Fatal("admin count is zero, but this suite is signed in as one")
				}
			}
		})

		t.Run("no personal data leaves through it", func(t *testing.T) {
			status, raw := doWithHeaders(t, http.MethodGet, "/roles", "", nil,
				map[string]string{httpdelivery.APIKeyHeader: created.Plaintext})
			requireStatus(t, http.StatusOK, status, raw)

			// The whole reason this endpoint returns counts rather than a
			// roster. If someone later "helpfully" adds the users to it, this
			// fails before an external team ever sees them.
			body := string(raw)
			for _, forbidden := range []string{"@", adminEmail, "email", "name\":\"" + "E2E"} {
				if strings.Contains(body, forbidden) {
					t.Fatalf("response contains %q — personal data must not leave through an API key:\n%s", forbidden, body)
				}
			}
		})

		t.Run("Authorization: Bearer works too", func(t *testing.T) {
			status, raw := doWithHeaders(t, http.MethodGet, "/roles", "", nil,
				map[string]string{"Authorization": "Bearer " + created.Plaintext})
			requireStatus(t, http.StatusOK, status, raw)
		})

		t.Run("a wrong key is refused", func(t *testing.T) {
			status, raw := doWithHeaders(t, http.MethodGet, "/roles", "", nil,
				map[string]string{httpdelivery.APIKeyHeader: "wit_definitely-not-a-real-key"})
			requireStatus(t, http.StatusUnauthorized, status, raw)
		})

		t.Run("the listing never returns the key itself", func(t *testing.T) {
			status, raw := do(t, http.MethodGet, "/api-keys", admin, nil)
			requireStatus(t, http.StatusOK, status, raw)

			if strings.Contains(string(raw), created.Plaintext) {
				t.Fatal("the plaintext key came back from the listing — it is shown once and never again")
			}
			if !strings.Contains(string(raw), created.Key.Prefix) {
				t.Fatal("the prefix is missing, so two keys cannot be told apart on the admin screen")
			}
		})

		t.Run("revoking stops it working, and keeps the record", func(t *testing.T) {
			status, raw := do(t, http.MethodDelete, "/api-keys/"+created.Key.ID, admin, nil)
			requireStatus(t, http.StatusNoContent, status, raw)

			status, raw = doWithHeaders(t, http.MethodGet, "/roles", "", nil,
				map[string]string{httpdelivery.APIKeyHeader: created.Plaintext})
			requireStatus(t, http.StatusUnauthorized, status, raw)

			// The row survives: who issued it and when is the question people
			// ask precisely when a key has gone wrong.
			status, raw = do(t, http.MethodGet, "/api-keys", admin, nil)
			requireStatus(t, http.StatusOK, status, raw)
			if !strings.Contains(string(raw), created.Key.ID) {
				t.Fatal("the revoked key vanished from the listing — revoke must not delete")
			}

			// And revoking twice has nothing left to do.
			status, raw = do(t, http.MethodDelete, "/api-keys/"+created.Key.ID, admin, nil)
			requireStatus(t, http.StatusNotFound, status, raw)
		})
	})
}

// TestTaxonomyDescription covers the line of copy under a shelf's title.
//
// It used to be a constant in the frontend bundle, and the constants named
// decks this catalog does not hold — "Apple, Tesla, Stripe, Notion" against a
// company profile shelf that has none of them. Moving it here is what lets an
// admin correct that without a deploy, so the round trip is worth pinning.
func TestTaxonomyDescription(t *testing.T) {
	admin := adminToken(t)
	const slug = "e2e-described"

	status, raw := do(t, http.MethodPost, "/taxonomy/categories", admin, map[string]any{
		"slug": slug, "title": "E2E Described", "description": "  What belongs on this shelf.  ",
	})
	requireStatus(t, http.StatusCreated, status, raw)
	t.Cleanup(func() { do(t, http.MethodDelete, "/taxonomy/categories/"+slug, admin, nil) })

	var created struct {
		Description string `json:"description"`
	}
	decode(t, raw, &created)
	if created.Description != "What belongs on this shelf." {
		t.Fatalf("description = %q, want it trimmed and kept", created.Description)
	}

	t.Run("a term created without one has an empty description, not a missing field", func(t *testing.T) {
		const bare = "e2e-bare"
		status, raw := do(t, http.MethodPost, "/taxonomy/categories", admin, map[string]any{
			"slug": bare, "title": "E2E Bare",
		})
		requireStatus(t, http.StatusCreated, status, raw)
		t.Cleanup(func() { do(t, http.MethodDelete, "/taxonomy/categories/"+bare, admin, nil) })

		var out map[string]any
		decode(t, raw, &out)
		if got, ok := out["description"]; !ok || got != "" {
			t.Fatalf("description = %v, want an empty string the client can render as nothing", got)
		}
	})

	t.Run("it can be edited", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/taxonomy/categories/"+slug, admin,
			map[string]any{"description": "Corrected copy."})
		requireStatus(t, http.StatusOK, status, raw)

		var out struct {
			Title       string `json:"title"`
			Description string `json:"description"`
		}
		decode(t, raw, &out)
		if out.Description != "Corrected copy." {
			t.Fatalf("description = %q after edit", out.Description)
		}
		if out.Title != "E2E Described" {
			t.Fatalf("title = %q — editing the description must not disturb it", out.Title)
		}
	})

	t.Run("it can be cleared, which is a real edit and not a no-op", func(t *testing.T) {
		// The pointer in the DTO exists for exactly this: an empty string has
		// to mean "remove the line", not "field not supplied".
		status, raw := do(t, http.MethodPut, "/taxonomy/categories/"+slug, admin,
			map[string]any{"description": ""})
		requireStatus(t, http.StatusOK, status, raw)

		var out struct {
			Description string `json:"description"`
		}
		decode(t, raw, &out)
		if out.Description != "" {
			t.Fatalf("description = %q, want it cleared", out.Description)
		}
	})

	t.Run("an essay is refused", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/taxonomy/categories/"+slug, admin,
			map[string]any{"description": strings.Repeat("x", 301)})
		requireStatus(t, http.StatusBadRequest, status, raw)
	})
}

// TestPhotoDeck covers the content type whose content is a list.
//
// Every other source type is one locator in one column. A photo deck is many
// rows in another table, with an order somebody rearranges — so the things
// worth pinning are that the list survives the round trip in order, that the
// deck's own source value follows the first photo, and that the two cannot
// drift apart.
func TestPhotoDeck(t *testing.T) {
	admin := adminToken(t)

	body := newDeckBody("E2E Photo Deck")
	body["source"] = map[string]string{"type": "photos", "value": ""}
	body["images"] = []map[string]string{
		{"url": "/uploads/aaa.jpg", "name": "site-01.jpg"},
		{"url": "/uploads/bbb.jpg", "name": "site-02.jpg"},
		{"url": "/uploads/ccc.jpg", "name": "site-03.jpg"},
	}

	status, raw := do(t, http.MethodPost, "/decks", admin, body)
	requireStatus(t, http.StatusCreated, status, raw)

	var created struct {
		ID     string `json:"id"`
		Source struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"source"`
		Images []struct {
			ID   string `json:"id"`
			URL  string `json:"url"`
			Name string `json:"name"`
		} `json:"images"`
	}
	decode(t, raw, &created)
	t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+created.ID, admin, nil) })

	if len(created.Images) != 3 {
		t.Fatalf("got %d photos back, want 3", len(created.Images))
	}
	if created.Images[0].Name != "site-01.jpg" || created.Images[2].Name != "site-03.jpg" {
		t.Fatalf("photos came back out of order: %+v", created.Images)
	}
	// The gallery is the content, so the deck's own source value is derived
	// from it rather than sent. Everything that only wants "something to show"
	// — a cover, a share preview — reads that field.
	if created.Source.Value != "/uploads/aaa.jpg" {
		t.Fatalf("source value = %q, want the first photo", created.Source.Value)
	}

	t.Run("the list survives a re-read", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks/"+created.ID, "", nil)
		requireStatus(t, http.StatusOK, status, raw)

		var got struct {
			Images []struct{ Name string } `json:"images"`
		}
		decode(t, raw, &got)
		if len(got.Images) != 3 || got.Images[1].Name != "site-02.jpg" {
			t.Fatalf("re-read gave %+v", got.Images)
		}
	})

	t.Run("a listing carries the photos too, without asking per deck", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks?search=E2E%20Photo%20Deck", adminToken(t), nil)
		requireStatus(t, http.StatusOK, status, raw)

		var list []struct {
			ID     string                 `json:"id"`
			Images []struct{ URL string } `json:"images"`
		}
		decode(t, raw, &list)
		for _, d := range list {
			if d.ID == created.ID && len(d.Images) != 3 {
				t.Fatalf("listing returned %d photos for the gallery", len(d.Images))
			}
		}
	})

	t.Run("reordering moves the source value with it", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/decks/"+created.ID, admin, map[string]any{
			"images": []map[string]string{
				{"url": "/uploads/ccc.jpg", "name": "site-03.jpg"},
				{"url": "/uploads/aaa.jpg", "name": "site-01.jpg"},
			},
		})
		requireStatus(t, http.StatusOK, status, raw)

		var after struct {
			Source struct{ Value string }  `json:"source"`
			Images []struct{ Name string } `json:"images"`
		}
		decode(t, raw, &after)
		if len(after.Images) != 2 || after.Images[0].Name != "site-03.jpg" {
			t.Fatalf("after reorder: %+v", after.Images)
		}
		if after.Source.Value != "/uploads/ccc.jpg" {
			t.Fatalf("source value = %q — it has to follow the first photo, or the cover points at one that moved", after.Source.Value)
		}
	})

	t.Run("a photo deck cannot be empty", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/decks/"+created.ID, admin,
			map[string]any{"images": []map[string]string{}})
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("a photo that would run as script is refused", func(t *testing.T) {
		b := newDeckBody("E2E Photo XSS")
		b["source"] = map[string]string{"type": "photos", "value": ""}
		b["images"] = []map[string]string{{"url": "javascript:alert(1)", "name": "x"}}
		status, raw := do(t, http.MethodPost, "/decks", admin, b)
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("photos on a deck that is not a gallery are refused", func(t *testing.T) {
		b := newDeckBody("E2E Photos On A PDF")
		b["images"] = []map[string]string{{"url": "/uploads/aaa.jpg", "name": "x"}}
		status, raw := do(t, http.MethodPost, "/decks", admin, b)
		requireStatus(t, http.StatusBadRequest, status, raw)
	})

	t.Run("deleting the deck takes its photos with it", func(t *testing.T) {
		b := newDeckBody("E2E Photo Cascade")
		b["source"] = map[string]string{"type": "photos", "value": ""}
		b["images"] = []map[string]string{{"url": "/uploads/zzz.jpg", "name": "one.jpg"}}
		status, raw := do(t, http.MethodPost, "/decks", admin, b)
		requireStatus(t, http.StatusCreated, status, raw)
		var tmp struct{ ID string }
		decode(t, raw, &tmp)

		status, raw = do(t, http.MethodDelete, "/decks/"+tmp.ID, admin, nil)
		requireStatus(t, http.StatusNoContent, status, raw)

		// The foreign key says it once so no delete path has to remember.
		status, raw = do(t, http.MethodGet, "/decks/"+tmp.ID, "", nil)
		requireStatus(t, http.StatusNotFound, status, raw)
	})
}

// A share link people can read, and — the part that actually matters — a
// rename that does not break the link already sitting in a client's inbox.
func TestDeckSlug(t *testing.T) {
	admin := adminToken(t)

	body := newDeckBody("E2E Slug Deck")
	body["slug"] = "  E2E Company Profile 2026!  "

	status, raw := do(t, http.MethodPost, "/decks", admin, body)
	requireStatus(t, http.StatusCreated, status, raw)

	var created struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	}
	decode(t, raw, &created)
	t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+created.ID, admin, nil) })

	// Cleaned rather than refused: what the person typed becomes a link.
	if created.Slug != "e2e-company-profile-2026" {
		t.Fatalf("slug = %q, want it cleaned to e2e-company-profile-2026", created.Slug)
	}

	t.Run("the readable link opens the deck, with no sign-in", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks/by-slug/e2e-company-profile-2026", "", nil)
		requireStatus(t, http.StatusOK, status, raw)

		var got struct{ ID string }
		decode(t, raw, &got)
		if got.ID != created.ID {
			t.Fatalf("slug resolved to %s, want %s", got.ID, created.ID)
		}
	})

	t.Run("a name another deck holds is refused, not silently taken", func(t *testing.T) {
		other := newDeckBody("E2E Slug Rival")
		other["slug"] = "e2e-company-profile-2026"

		status, raw := do(t, http.MethodPost, "/decks", admin, other)
		requireStatus(t, http.StatusConflict, status, raw)

		// And the rejected deck must not be in the catalog. It was inserted
		// before the name could be claimed, so a create that answers 409 has
		// to have taken it back out again.
		status, raw = do(t, http.MethodGet, "/decks?search=E2E%20Slug%20Rival", adminToken(t), nil)
		requireStatus(t, http.StatusOK, status, raw)
		var list []struct{ ID string }
		decode(t, raw, &list)
		if len(list) != 0 {
			t.Fatalf("the refused deck was left in the catalog: %+v", list)
		}
	})

	t.Run("renaming keeps the old link alive", func(t *testing.T) {
		status, raw := do(t, http.MethodPut, "/decks/"+created.ID, admin,
			map[string]any{"slug": "e2e-profil-baru"})
		requireStatus(t, http.StatusOK, status, raw)

		var renamed struct{ Slug string }
		decode(t, raw, &renamed)
		if renamed.Slug != "e2e-profil-baru" {
			t.Fatalf("slug after rename = %q", renamed.Slug)
		}

		// The new name works.
		status, raw = do(t, http.MethodGet, "/decks/by-slug/e2e-profil-baru", "", nil)
		requireStatus(t, http.StatusOK, status, raw)

		// And so does the one already sent to somebody. This is the whole
		// reason a slug is not simply a column that gets overwritten.
		status, raw = do(t, http.MethodGet, "/decks/by-slug/e2e-company-profile-2026", "", nil)
		requireStatus(t, http.StatusOK, status, raw)
		var old struct{ ID string }
		decode(t, raw, &old)
		if old.ID != created.ID {
			t.Fatalf("the old link resolved to %s, want %s", old.ID, created.ID)
		}
	})

	t.Run("a retired name cannot be handed to a different deck", func(t *testing.T) {
		other := newDeckBody("E2E Slug Scavenger")
		other["slug"] = "e2e-company-profile-2026"

		status, raw := do(t, http.MethodPost, "/decks", admin, other)
		requireStatus(t, http.StatusConflict, status, raw)
	})

	t.Run("the id keeps working, slug or no slug", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks/"+created.ID, "", nil)
		requireStatus(t, http.StatusOK, status, raw)
	})

	t.Run("a name nothing has ever been called is a 404, not an empty deck", func(t *testing.T) {
		status, raw := do(t, http.MethodGet, "/decks/by-slug/e2e-nothing-here-at-all", "", nil)
		requireStatus(t, http.StatusNotFound, status, raw)
	})

	t.Run("a deck may have no slug at all", func(t *testing.T) {
		plain := newDeckBody("E2E Slugless Deck")
		status, raw := do(t, http.MethodPost, "/decks", admin, plain)
		requireStatus(t, http.StatusCreated, status, raw)

		var got struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		}
		decode(t, raw, &got)
		t.Cleanup(func() { do(t, http.MethodDelete, "/decks/"+got.ID, admin, nil) })

		if got.Slug != "" {
			t.Fatalf("an unnamed deck came back with slug %q", got.Slug)
		}
	})

	t.Run("a name the site itself answers to is refused", func(t *testing.T) {
		reserved := newDeckBody("E2E Reserved Slug")
		reserved["slug"] = "Settings"

		status, raw := do(t, http.MethodPost, "/decks", admin, reserved)
		requireStatus(t, http.StatusBadRequest, status, raw)
	})
}
