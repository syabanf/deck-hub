// Package stress load-tests the real HTTP API against a real PostgreSQL
// database and reports throughput + latency percentiles per scenario.
//
// It doubles as a regression guard: every scenario fails the test if the error
// rate exceeds the allowed threshold, so a deadlock, pool exhaustion, or
// timeout regression shows up as a red build rather than a slow graph.
//
// Opt-in (it WIPES the target database):
//
//	make stress
//	# or tune it:
//	STRESS_DATABASE_URL="postgres://wit:wit@localhost:5432/wit_test?sslmode=disable" \
//	STRESS_CONCURRENCY=100 STRESS_DURATION=5s STRESS_DECKS=500 \
//	  go test ./test/stress/... -run TestStress -v
package stress

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/google/uuid"

	httpdelivery "github.com/wit/wit-backend/internal/delivery/http"
	"github.com/wit/wit-backend/internal/domain"
	"github.com/wit/wit-backend/internal/repository/postgres"
	"github.com/wit/wit-backend/internal/storage/local"
	"github.com/wit/wit-backend/internal/usecase"
)

const (
	adminEmail    = "admin@wit.id"
	adminPassword = "admin1234"
	// Anything above this fraction of failed requests fails the scenario.
	maxErrorRate = 0.01
)

var (
	srv         *httptest.Server
	dbPool      *pgxpool.Pool
	adminJWT    string
	sampleDeck  string
	concurrency = envInt("STRESS_CONCURRENCY", 50)
	duration    = envDuration("STRESS_DURATION", 3*time.Second)
	deckCount   = envInt("STRESS_DECKS", 300)

	// One shared client with a wide connection pool: we want to measure the
	// server, not TCP handshake churn.
	client = &http.Client{
		Timeout: 15 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        1000,
			MaxIdleConnsPerHost: 1000,
			IdleConnTimeout:     90 * time.Second,
		},
	}
)

func envInt(key string, def int) int {
	if v := os.Getenv(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return def
}

func envDuration(key string, def time.Duration) time.Duration {
	if v := os.Getenv(key); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			return d
		}
	}
	return def
}

func TestMain(m *testing.M) {
	dsn := os.Getenv("STRESS_DATABASE_URL")
	if dsn == "" {
		fmt.Println("STRESS_DATABASE_URL not set — skipping stress suite")
		os.Exit(0)
	}

	ctx := context.Background()

	// Clean schema, then load it up with a realistic amount of data. Drop
	// favorites first so a leftover FK from an e2e run can't block the reset.
	// Down newest-first, then up, both read from the migrations directory.
	// The hand-kept down list this replaced had to be remembered every time a
	// table gained a foreign key into users or decks, and was not.
	for _, f := range append(schemaDowns(), schemaUps()...) {
		if err := execSQLFile(ctx, dsn, filepath.Join("..", "..", "migrations", f)); err != nil {
			fmt.Printf("migration %s: %v\n", f, err)
			os.Exit(1)
		}
	}
	if err := seedDecks(ctx, dsn, deckCount); err != nil {
		fmt.Printf("seed decks: %v\n", err)
		os.Exit(1)
	}

	pool, err := postgres.NewPool(ctx, dsn)
	if err != nil {
		fmt.Printf("connect: %v\n", err)
		os.Exit(1)
	}
	defer pool.Close()
	dbPool = pool

	uploadDir, err := os.MkdirTemp("", "wit-stress-uploads-*")
	if err != nil {
		fmt.Printf("temp dir: %v\n", err)
		os.Exit(1)
	}
	defer os.RemoveAll(uploadDir)
	store, _ := local.New(uploadDir, "/uploads")

	userUC := usecase.NewUserUsecase(postgres.NewUserRepository(pool))
	deckUC := usecase.NewDeckUsecase(postgres.NewDeckRepository(pool), postgres.NewTaxonomyRepository(pool))
	tokens := httpdelivery.NewTokenManager("stress-secret", time.Hour)
	files := httpdelivery.NewFileSigner("stress-secret")

	// Wired as production wires it, so the numbers include the account lookup
	// every authenticated request now does. Measuring a cheaper server than
	// the one that runs is the whole way a load test misleads.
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

	srv = httptest.NewServer(httpdelivery.NewRouter(httpdelivery.RouterDeps{
		Auth:      httpdelivery.NewAuthHandler(userUC, tokens),
		Users:     httpdelivery.NewUserHandler(userUC),
		Decks:     httpdelivery.NewDeckHandler(deckUC, files),
		Uploads:   httpdelivery.NewUploadHandler(store, 25<<20, files),
		Tokens:    tokens,
		UploadDir: store.Dir(),
		Files:     files,
		// This suite measures backend capacity, and every request comes from one
		// address — the production auth allowance would turn the login scenario
		// into a measurement of the rate limiter instead of bcrypt. Raised here;
		// the limiter's own behaviour is asserted in the e2e suite.
		AuthRateIP:      1_000_000,
		AuthRateAccount: 1_000_000,
	}))
	defer srv.Close()

	if err := bootstrap(); err != nil {
		fmt.Printf("bootstrap: %v\n", err)
		os.Exit(1)
	}

	os.Exit(m.Run())
}

// schemaDowns lists every down-migration, newest first — the order the
// dependencies require, and the one golang-migrate itself uses.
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

// schemaUps lists the up-migrations, in order, that build the schema this
// harness measures. Read from the directory rather than kept by hand — the
// list it replaced had fallen a migration behind, which meant measuring a
// schema production does not have. The seeds are skipped: this suite creates
// its own data.
func schemaUps() []string {
	skip := map[string]bool{
		"000002_seed_catalog.up.sql":         true,
		"000003_seed_demo_accounts.up.sql":   true,
		"000006_seed_team_accounts.up.sql":   true,
		"000009_remove_demo_accounts.up.sql": true,
	}
	matches, err := filepath.Glob(filepath.Join("..", "..", "migrations", "*.up.sql"))
	if err != nil || len(matches) == 0 {
		fmt.Printf("list migrations: %v\n", err)
		os.Exit(1)
	}
	sort.Strings(matches)

	ups := make([]string, 0, len(matches))
	for _, m := range matches {
		if name := filepath.Base(m); !skip[name] {
			ups = append(ups, name)
		}
	}
	return ups
}

func execSQLFile(ctx context.Context, dsn, path string) error {
	b, err := os.ReadFile(path)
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
	_, err = conn.Exec(ctx, string(b))
	return err
}

// seedDecks bulk-inserts n decks so list responses have realistic weight.
func seedDecks(ctx context.Context, dsn string, n int) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `
		INSERT INTO decks (title, subtitle, author, year, category, industry, tags,
		                   source_type, source_value, description, featured, view_count)
		SELECT
		  'Stress Deck ' || g,
		  'generated for load testing',
		  'Load Generator',
		  2018 + (g % 8),
		  (ARRAY['company-profile','iconic','design','engineering','strategy','keynotes'])[1 + (g % 6)],
		  (ARRAY['tech','finance','media','mobility','enterprise'])[1 + (g % 5)],
		  ARRAY['stress','load'],
		  (ARRAY['gslides','url','video'])[1 + (g % 3)],
		  'https://example.com/deck/' || g,
		  'A deck generated to give the list endpoint realistic payload weight.',
		  false,
		  (g * 7) % 500
		FROM generate_series(1, $1) g`, n)
	return err
}

// bootstrap grabs a token and a deck id for the scenarios that need them.
func bootstrap() error {
	body, _ := json.Marshal(map[string]string{"email": adminEmail, "password": adminPassword})
	res, err := client.Post(srv.URL+"/auth/login", "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	var out struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return err
	}
	adminJWT = out.Token

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/decks?limit=1", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+adminJWT)
	res2, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res2.Body.Close()
	var decks []struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(res2.Body).Decode(&decks); err != nil {
		return err
	}
	if len(decks) == 0 {
		return fmt.Errorf("no decks seeded")
	}
	sampleDeck = decks[0].ID
	return nil
}

// ---------- harness ----------

type report struct {
	name      string
	total     int64
	failed    int64
	latencies []time.Duration
	elapsed   time.Duration
	bytes     int64
}

func (r *report) rps() float64 { return float64(r.total) / r.elapsed.Seconds() }

func (r *report) errRate() float64 {
	if r.total == 0 {
		return 1
	}
	return float64(r.failed) / float64(r.total)
}

func (r *report) pct(p float64) time.Duration {
	if len(r.latencies) == 0 {
		return 0
	}
	i := int(p * float64(len(r.latencies)-1))
	return r.latencies[i]
}

// request performs one call; returns latency, bytes read, and whether it failed.
type requestFn func() (status int, n int64, err error)

// run drives `conc` workers against fn for `dur` and collects a report.
func run(name string, conc int, dur time.Duration, fn requestFn) *report {
	var (
		total, failed, nbytes int64
		mu                    sync.Mutex
		all                   []time.Duration
		wg                    sync.WaitGroup
	)
	deadline := time.Now().Add(dur)
	start := time.Now()

	for i := 0; i < conc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			local := make([]time.Duration, 0, 1024)
			for time.Now().Before(deadline) {
				t0 := time.Now()
				status, n, err := fn()
				lat := time.Since(t0)
				local = append(local, lat)
				atomic.AddInt64(&total, 1)
				atomic.AddInt64(&nbytes, n)
				if err != nil || status < 200 || status >= 400 {
					atomic.AddInt64(&failed, 1)
				}
			}
			mu.Lock()
			all = append(all, local...)
			mu.Unlock()
		}()
	}
	wg.Wait()

	sort.Slice(all, func(i, j int) bool { return all[i] < all[j] })
	return &report{
		name: name, total: total, failed: failed,
		latencies: all, elapsed: time.Since(start), bytes: nbytes,
	}
}

// drain fully reads and closes the body so the connection can be reused.
func drain(res *http.Response) int64 {
	n, _ := io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return n
}

func get(path string) requestFn {
	return func() (int, int64, error) {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		// The listing needs an account; the routes that do not ignore this.
		req.Header.Set("Authorization", "Bearer "+adminJWT)
		res, err := client.Do(req)
		if err != nil {
			return 0, 0, err
		}
		return res.StatusCode, drain(res), nil
	}
}

func postJSON(path, token string, body any) requestFn {
	raw, _ := json.Marshal(body)
	return func() (int, int64, error) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(raw))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := client.Do(req)
		if err != nil {
			return 0, 0, err
		}
		return res.StatusCode, drain(res), nil
	}
}

func (r *report) log(t *testing.T) {
	t.Helper()
	t.Logf(
		"%-22s %7d reqs  %8.0f rps  err %5.2f%%  p50 %7s  p90 %7s  p99 %7s  max %7s  %6.1f MB",
		r.name, r.total, r.rps(), r.errRate()*100,
		r.pct(0.50).Round(time.Microsecond*100),
		r.pct(0.90).Round(time.Microsecond*100),
		r.pct(0.99).Round(time.Microsecond*100),
		r.pct(1.0).Round(time.Microsecond*100),
		float64(r.bytes)/(1024*1024),
	)
	if r.errRate() > maxErrorRate {
		t.Errorf("%s: error rate %.2f%% exceeds %.2f%% (%d/%d failed)",
			r.name, r.errRate()*100, maxErrorRate*100, r.failed, r.total)
	}
}

// ---------- scenarios ----------

// countDecks reports the current table size so each phase's numbers are
// interpretable (the create scenario deliberately grows it).
func countDecks(t *testing.T) int {
	t.Helper()
	var n int
	if err := dbPool.QueryRow(context.Background(), "SELECT count(*) FROM decks").Scan(&n); err != nil {
		t.Fatalf("count decks: %v", err)
	}
	return n
}

func TestStress(t *testing.T) {
	t.Logf("config: concurrency=%d duration=%s seeded_decks=%d", concurrency, duration, deckCount)

	// Phases run read-only first, then mutation last, so the baseline numbers
	// aren't skewed by rows an earlier phase inserted.
	t.Run("1-read", func(t *testing.T) {
		t.Logf("table size: %d decks", countDecks(t))
		run("GET /healthz", concurrency, duration, get("/healthz")).log(t)
		run("GET /decks/{id}", concurrency, duration, get("/decks/"+sampleDeck)).log(t)
		run("GET /decks?category=", concurrency, duration, get("/decks?category=engineering")).log(t)
		run("GET /decks (full list)", concurrency, duration, get("/decks")).log(t)
	})

	// Realistic browse traffic: mostly listing, some detail, a few view bumps.
	t.Run("2-mixed", func(t *testing.T) {
		list := get("/decks")
		detail := get("/decks/" + sampleDeck)
		views := postJSON("/decks/"+sampleDeck+"/views", "", nil)
		run("mixed browse (80/15/5)", concurrency, duration, func() (int, int64, error) {
			switch n := rand.Intn(100); {
			case n < 80:
				return list()
			case n < 95:
				return detail()
			default:
				return views()
			}
		}).log(t)
	})

	// bcrypt is deliberately expensive; this measures that cost, so it runs at
	// lower concurrency to avoid simply queueing on CPU.
	t.Run("3-auth", func(t *testing.T) {
		conc := concurrency / 5
		if conc < 1 {
			conc = 1
		}
		run("POST /auth/login (bcrypt)", conc, duration, postJSON("/auth/login", "", map[string]string{
			"email": adminEmail, "password": adminPassword,
		})).log(t)
	})

	t.Run("4-write", func(t *testing.T) {
		// Every worker hammers the same row — worst-case write contention.
		run("POST /decks/{id}/views", concurrency, duration,
			postJSON("/decks/"+sampleDeck+"/views", "", nil)).log(t)

		// This one grows the table by design; it runs last.
		run("POST /decks (create)", concurrency, duration, postJSON("/decks", adminJWT, map[string]any{
			"title": "Stress Created", "category": "engineering", "industry": "tech",
			"tags":   []string{"stress"},
			"source": map[string]string{"type": "url", "value": "https://example.com/x"},
		})).log(t)
	})

	// The create phase leaves a large table behind — use it to prove the size of
	// a response no longer tracks the size of the table.
	//
	// This scenario used to show a 500x gap: GET /decks applied LIMIT only when
	// ?limit was passed, so by default it serialised every row (25 MB at 73k
	// decks). The usecase now applies a default page size, so an omitted limit
	// and an explicit one cost the same — a ~1x ratio here is the fix working,
	// not a missing measurement.
	//
	// The guard below is what stops the regression coming back: if someone
	// removes the default, the no-limit response balloons and this fails.
	t.Run("5-large-table", func(t *testing.T) {
		total := countDecks(t)
		t.Logf("table size: %d decks", total)

		noLimit := run("GET /decks (no ?limit)", concurrency, duration, get("/decks"))
		noLimit.log(t)
		paged := run("GET /decks?limit=50", concurrency, duration, get("/decks?limit=50"))
		paged.log(t)

		perReqMB := func(r *report) float64 {
			if r.total == 0 {
				return 0
			}
			return float64(r.bytes) / float64(r.total) / (1024 * 1024)
		}
		t.Logf("→ at %d decks: no-limit %.3f MB/req @ %.0f rps vs limit=50 %.3f MB/req @ %.0f rps",
			total, perReqMB(noLimit), noLimit.rps(), perReqMB(paged), paged.rps())

		// A page of 50 decks is a few tens of KB whatever the table size. Well
		// under a megabyte, and nowhere near the 25 MB an unbounded list cost.
		if mb := perReqMB(noLimit); mb > 1.0 {
			t.Errorf("GET /decks with no ?limit returned %.1f MB per request at %d decks — "+
				"the default page size is not being applied", mb, total)
		}
	})
}
