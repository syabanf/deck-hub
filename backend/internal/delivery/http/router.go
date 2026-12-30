package http

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/google/uuid"

	"github.com/wit/wit-backend/internal/domain"
)

// RouterDeps bundles everything the router needs to wire its routes. Handlers
// depend on narrow usecase interfaces, not concrete types or repositories.
type RouterDeps struct {
	Auth     *AuthHandler
	Register *RegistrationHandler
	Users    *UserHandler
	// WSystem is single sign-on. Nil leaves it unmounted.
	WSystem  *WSystemHandler
	Decks    *DeckHandler
	Taxonomy *TaxonomyHandler
	Settings *SettingsHandler
	Me       *MeHandler
	AuditLog *AuditHandler
	Demos    *DemoHandler
	APIKeys  *APIKeyHandler

	// APIKeys needs a verifier for the middleware in front of /roles. Nil
	// leaves both the external endpoint and the admin screen unmounted.
	APIKeyVerify apiKeyVerifier

	// AuditRepo records every write. Nil turns recording off; the log endpoint
	// is mounted separately, so a deployment can read history it is no longer
	// adding to.
	AuditRepo domain.AuditRepository

	// ActorEmail resolves the account behind a token, so the log keeps a name
	// even after that account is deleted.
	ActorEmail func(context.Context, uuid.UUID) string
	Uploads    *UploadHandler
	Favorites  *FavoriteHandler
	Progress   *ProgressHandler
	Docs       *DocsHandler
	Tokens     *TokenManager

	// UploadDir is the directory uploaded files are served from. When empty,
	// the static /uploads/* route is not mounted.
	UploadDir string

	// Files checks the signature every stored file is requested with. Nil
	// refuses all of them.
	Files *FileSigner

	// CORSOrigins are the browser origins allowed to call the API. Empty falls
	// back to the Vite dev origin.
	CORSOrigins []string

	// AuthRateIP/AuthRateAccount are the per-minute auth allowances. Zero uses
	// the defaults.
	AuthRateIP      int
	AuthRateAccount int
}

// downloadName sanitises a requested download filename.
//
// It ends up inside a Content-Disposition header, so anything that could close
// the quoted string or start a new header line has to go — a name carrying a
// newline could otherwise inject a header of the caller's choosing. Path
// separators go too: the value is a filename, and browsers differ on what they
// do with a path in one.
func downloadName(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r < 0x20 || r == 0x7f: // control characters, newlines included
			continue
		case r == '"' || r == '\\' || r == '/' || r == ';':
			b.WriteRune('-')
		default:
			b.WriteRune(r)
		}
		if b.Len() > 150 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// apiKeyAttemptsPerMinute caps wrong API keys from one address.
//
// Generous compared with the PIN, because the thing being guessed is 32 random
// bytes rather than four digits — nobody is brute-forcing their way in. It is
// here so a misconfigured client retrying in a loop, or somebody spraying old
// keys, is answered cheaply instead of costing a database lookup each time.
const apiKeyAttemptsPerMinute = 30

// ssoAttemptsPerMinute is per address, across the four SSO routes.
const ssoAttemptsPerMinute = 120

// NewRouter builds the chi router with middleware and all mounted routes.
func NewRouter(d RouterDeps) http.Handler {
	r := chi.NewRouter()

	// Standard middleware stack.
	r.Use(middleware.RequestID)
	r.Use(middleware.RealIP)
	r.Use(middleware.Logger)
	r.Use(middleware.Recoverer)
	// Above the server's own read/write timeouts in spirit but well below
	// them in value: an API call that has not finished in two minutes is
	// broken, while an upload or a download of a 25 MB deck legitimately
	// takes longer than the 30s this used to allow.
	r.Use(middleware.Timeout(2 * time.Minute))

	// Before the routes, so every write is covered by having been routed.
	r.Use(Audit(d.AuditRepo, d.ActorEmail))

	// CORS for the browser frontend (dev server, preview, or deployed PWA).
	origins := d.CORSOrigins
	if len(origins) == 0 {
		origins = []string{"http://localhost:5173"}
	}
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins: origins,
		AllowedMethods: []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodOptions},
		// PinHeader has to be listed, or the browser's preflight fails and the
		// Demo Center cannot be opened at all. Only visible where the app and
		// the API are on different origins — which is development, not
		// production, so it would have shipped looking fine.
		AllowedHeaders: []string{"Accept", "Authorization", "Content-Type", "X-Request-Id", PinHeader, APIKeyHeader},
		// Paging metadata is unreadable from JS unless it is exposed here.
		ExposedHeaders:   []string{"X-Request-Id", "X-Total-Count", "X-Limit", "X-Offset"},
		AllowCredentials: true,
		MaxAge:           300,
	}))

	// Liveness probe.
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// API reference. Public: the source it describes is public,
	// and a reference nobody can open is a reference nobody uses.
	if d.Docs != nil {
		r.Get("/docs", d.Docs.Page)
		r.Get("/openapi.yaml", d.Docs.Spec)
	}

	// Auth (public), rate limited on two axes at once — see ratelimit.go.
	//
	// The numbers are chosen so a person who fatfingers a password never notices
	// while a script does. 10 attempts/minute from one address covers a few typos
	// and a password-manager retry; 5/minute against one account is more than any
	// human needs and far less than a guessing run.
	ipBurst, accountBurst := d.AuthRateIP, d.AuthRateAccount
	if ipBurst <= 0 {
		ipBurst = 10
	}
	if accountBurst <= 0 {
		accountBurst = 5
	}
	ipLimiter := NewRateLimiter(ipBurst, time.Minute)
	accountLimiter := NewRateLimiter(accountBurst, time.Minute)

	// Self-service sign-up is mounted only when a registration handler is
	// supplied, so a deployment can leave it off entirely.
	r.Route("/auth", func(r chi.Router) {
		r.Group(func(r chi.Router) {
			r.Use(RateLimit(ipLimiter, ByIP))
			r.Use(RateLimit(accountLimiter, ByEmail))

			r.Post("/login", d.Auth.Login)
			if d.Register != nil {
				r.Post("/register", d.Register.Register)
				r.Post("/verify", d.Register.Verify)
				r.Post("/resend-verification", d.Register.Resend)
			}
		})

		// SSO has no password to guess, and a whole office may arrive from one
		// address, so it gets a roomier bucket of its own.
		if d.WSystem != nil {
			ssoLimiter := NewRateLimiter(ssoAttemptsPerMinute, time.Minute)
			r.Group(func(r chi.Router) {
				r.Use(RateLimit(ssoLimiter, ByIP))
				r.Get("/wsystem", d.WSystem.Start)
				r.Get("/wsystem/callback", d.WSystem.Callback)
				r.Get("/wsystem/status", d.WSystem.Status)
				r.Post("/wsystem/session", d.WSystem.Session)
			})
		}
	})

	// The signed-in account's own record. Any role, because a viewer has every
	// right to read and change their own and no business reading anyone
	// else's — /users below is the admin path and returns everybody.
	if d.Me != nil {
		// The password change is limited like a sign-in, because it is one:
		// it verifies the current password, so it is both an oracle for
		// guessing it and a way for any account to make the server run bcrypt
		// on demand. Keyed by account — the token is already required, so the
		// address says little.
		pwLimiter := NewRateLimiter(accountBurst, time.Minute)

		r.Route("/me", func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Get("/", d.Me.Get)
			r.Get("/decks", d.Me.Decks)
			r.With(RateLimit(pwLimiter, ByUser)).Put("/password", d.Me.ChangePassword)
		})
	}

	// The activity log. Admin only: it names every account and what they
	// changed, which is precisely the picture an attacker wants and nobody
	// else needs.
	if d.AuditLog != nil {
		r.Route("/audit", func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Use(RequireRole("admin"))
			r.Get("/", d.AuditLog.List)
		})
	}

	// Demo Center. Reading requires an account of any role — the rows carry
	// credentials in clear, so a guest or a shared link must not reach them —
	// and changing them is admin or editor, the same trust that manages the
	// catalog.
	if d.Demos != nil {
		r.Route("/demos", func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Get("/", d.Demos.List)

			// Before /{id}, or "pin" is parsed as a demo id. Admin only, and
			// deliberately not behind the PIN itself: it is how a forgotten
			// one gets replaced.
			r.With(RequireRole("admin")).Put("/pin", d.Demos.SetPin)

			r.Get("/{id}", d.Demos.Get)

			r.Group(func(r chi.Router) {
				r.Use(RequireRole("admin", "editor"))
				r.Post("/", d.Demos.Create)
				r.Put("/{id}", d.Demos.Update)
				r.Delete("/{id}", d.Demos.Delete)
			})
		})
	}

	// The one endpoint something outside this company can call, and the screen
	// that issues the keys for it.
	//
	// /roles is not behind JWTAuth: the caller is a machine belonging to
	// another team, with no account here and no way to get one. Its key is the
	// whole of its identity, which is why what sits behind it returns no
	// personal data — see RoleUsecase.
	if d.APIKeys != nil && d.APIKeyVerify != nil {
		// Wrong keys are counted per address. A caller with no valid key has
		// no other identity to charge guesses to.
		keyLimiter := NewRateLimiter(apiKeyAttemptsPerMinute, time.Minute)
		r.With(RequireAPIKey(d.APIKeyVerify, keyLimiter)).Get("/roles", d.APIKeys.Roles)

		// Issuing and revoking them is admin only, and behind a real account.
		r.Route("/api-keys", func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Use(RequireRole("admin"))
			r.Get("/", d.APIKeys.List)
			r.Post("/", d.APIKeys.Create)
			r.Delete("/{id}", d.APIKeys.Revoke)
		})
	}

	// Users: admin only, reads included.
	//
	// The listing used to be public. It returns every account's email and role,
	// which hands an attacker the exact target list — including which addresses
	// are admins — before they try a single password. Nothing outside the admin
	// screen needs it.
	r.Route("/users", func(r chi.Router) {
		r.Use(d.Tokens.JWTAuth)
		r.Use(RequireRole("admin"))
		r.Get("/", d.Users.List)
		r.Get("/{id}", d.Users.Get)
		r.Post("/", d.Users.Create)
		r.Put("/{id}", d.Users.Update)
		r.Delete("/{id}", d.Users.Delete)
	})

	// Decks: browsing the catalog takes an account, of any role. A single deck
	// does not: the share link is the access, and it opens that one deck.
	r.Route("/decks", func(r chi.Router) {
		r.With(d.Tokens.JWTAuth).Get("/", d.Decks.List)
		// Must be registered before /{id} so "stats" isn't parsed as a deck id.
		r.With(d.Tokens.JWTAuth).Get("/stats", d.Decks.Stats)
		// Likewise "by-slug". Its own path rather than letting /{id} accept
		// either: a slug that happens to parse as a UUID would otherwise be
		// ambiguous, and the two lookups have different not-found meanings.
		r.Get("/by-slug/{slug}", d.Decks.GetBySlug)
		r.Get("/{id}", d.Decks.Get)
		r.Post("/{id}/views", d.Decks.IncrementViews)

		r.Group(func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Use(RequireRole("admin", "editor"))
			r.Post("/", d.Decks.Create)
			r.Put("/{id}", d.Decks.Update)
			r.Delete("/{id}", d.Decks.Delete)
		})
	})

	// Taxonomy: the master lists decks are browsed by — categories, industries
	// and source types. Reads are public because the browse UI needs them
	// before anyone signs in; writes are admin only. An editor adding a deck
	// picks from these lists, but adding to them changes the shape of the
	// catalog and the site's own navigation, which is not a per-deck decision.
	if d.Taxonomy != nil {
		r.Route("/taxonomy/{kind}", func(r chi.Router) {
			r.Get("/", d.Taxonomy.List)
			// Before /{slug}, or "unknown" is parsed as a term to look up.
			r.Get("/unknown", d.Taxonomy.Unknown)
			r.Get("/{slug}", d.Taxonomy.Get)

			r.Group(func(r chi.Router) {
				r.Use(d.Tokens.JWTAuth)
				r.Use(RequireRole("admin"))
				r.Post("/", d.Taxonomy.Create)
				r.Put("/{slug}", d.Taxonomy.Update)
				r.Delete("/{slug}", d.Taxonomy.Delete)
			})
		})
	}

	// Settings: read by anyone, because the navigation needs them before a
	// visitor has signed in and none of the values are secret. Written by
	// admins only.
	if d.Settings != nil {
		r.Get("/settings", d.Settings.Get)
		r.Group(func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Use(RequireRole("admin"))
			r.Put("/settings", d.Settings.Update)
		})
	}

	// Uploads: writing requires an authenticated admin/editor; reading a stored
	// file requires the signed link that comes with its deck. See FileSigner.
	if d.Uploads != nil {
		r.Group(func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Use(RequireRole("admin", "editor"))
			r.Post("/uploads", d.Uploads.Upload)
		})
	}
	if d.UploadDir != "" {
		fileServer := http.StripPrefix("/uploads/", http.FileServer(http.Dir(d.UploadDir)))
		r.Get("/uploads/*", func(w http.ResponseWriter, r *http.Request) {
			if !d.Files.Valid(r) {
				// no-store, or Cloudflare may remember the refusal by path.
				w.Header().Set("Cache-Control", "no-store")
				writeErrorMsg(w, http.StatusForbidden, "forbidden",
					"this file link is missing its signature or has expired")
				return
			}
			// private keeps shared caches out. Cloudflare stores .pdf and .jpg
			// by default and answers later requests itself, so a copy there
			// would outlive the expiry this link was given.
			w.Header().Set("Cache-Control", "private, max-age=3600")

			// Uploads are attacker-supplied bytes served from the API's own
			// origin. Content-Type is derived from the extension, so a file
			// named .pdf holding HTML is already labelled application/pdf —
			// but without nosniff a browser may ignore that label, sniff the
			// HTML and execute its scripts against this origin.
			w.Header().Set("X-Content-Type-Options", "nosniff")

			// ?download=<name> saves the file under a readable name instead of
			// the UUID it is stored as. The stored name stays a UUID on
			// purpose — a client-supplied filename in the path could traverse
			// directories or overwrite an existing upload — so the readable
			// name is carried here, where it names a download and nothing else.
			//
			// The header rather than the frontend's `download` attribute,
			// because that attribute is ignored cross-origin, and in
			// development the app and the API are on different ports.
			if name := downloadName(r.URL.Query().Get("download")); name != "" {
				w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
			}
			fileServer.ServeHTTP(w, r)
		})
	}

	// Favorites ("My Library") — always scoped to the authenticated user, so
	// every route requires a token but no particular role (viewers can favorite).
	// Viewing progress ("Continue watching") — private per-user history, so every
	// route needs a token but no particular role.
	if d.Progress != nil {
		r.Route("/progress", func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Get("/", d.Progress.List)
			r.Put("/{deckId}", d.Progress.Save)
			r.Delete("/{deckId}", d.Progress.Delete)
		})
	}

	if d.Favorites != nil {
		r.Route("/favorites", func(r chi.Router) {
			r.Use(d.Tokens.JWTAuth)
			r.Get("/", d.Favorites.List)
			r.Put("/{deckId}", d.Favorites.Add)
			r.Delete("/{deckId}", d.Favorites.Remove)
		})
	}

	return r
}
