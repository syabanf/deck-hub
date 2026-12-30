# WIT

A Netflix-style catalog for presentation decks. Browse company profiles, iconic
pitch decks, engineering talks and keynotes; play PDFs, Google Slides and video
inline; bookmark what matters and pick up where you left off.

React + Vite frontend, Go + PostgreSQL backend, JSON over HTTP.

---

## Contents

- [Quick start](#quick-start) · [Demo accounts](#demo-accounts)
- [How it fits together](#how-it-fits-together) · [Database](#database)
- [API](#api) — [auth](#authentication) · [errors](#errors) · [paging](#paging) · [endpoints](#endpoints)
- [Uploads](#uploads) · [Testing](#testing) · [Deploying](#deploying)

Deeper references, all kept in sync with the code:

| Document | For |
| --- | --- |
| `/docs` on the running API | Browsing the reference in a page |
| [`backend/docs/openapi.yaml`](backend/docs/openapi.yaml) | The contract — client generators, Postman/Insomnia |
| [`backend/docs/API.md`](backend/docs/API.md) | The same reference in Markdown, with runnable curl |
| [`backend/docs/ACCOUNTS.md`](backend/docs/ACCOUNTS.md) | Demo accounts, in Indonesian, for walkthroughs |
| [`backend/README.md`](backend/README.md) | Backend internals: architecture, env vars, make targets |
| [`docs/DEV_SETUP.md`](docs/DEV_SETUP.md) | This machine: ports, databases, what not to touch |
| [`docs/DEPLOY.md`](docs/DEPLOY.md) | Deploying to production, step by step |
| [`docs/BACKUP.md`](docs/BACKUP.md) | What to back up, how, and how to restore it |
| [`docs/RELEASE_CHECKLIST.md`](docs/RELEASE_CHECKLIST.md) | The gates to clear before a release |

---

## Quick start

You need **Go 1.21+**, **Node 18+**, and **PostgreSQL 16+** (or Docker).

```bash
# 1. Database
cd backend && make docker-up          # or use your own Postgres

# 2. Config — every variable is pre-filled; only JWT_SECRET needs a real value
cp .env.example .env && $EDITOR .env

# 3. Schema + seed data
make migrate-up

# 4. API on :8080
make run
```

```bash
# 5. Frontend on :5173, in another terminal
cp .env.example .env          # VITE_API_URL, pointing at the API above
npm install && npm run dev
```

### Environment variables

Both `.env.example` files carry every variable the code reads, pre-filled with
the default it already applies — copy, and only `JWT_SECRET` needs changing.
The real `.env` files are gitignored; only the templates are committed.

**Backend** — [`backend/.env.example`](backend/.env.example)

| Variable | Default | Notes |
| --- | --- | --- |
| `DB_HOST` `DB_PORT` | `localhost` `5432` | |
| `DB_USER` `DB_PASSWORD` `DB_NAME` | `wit` `wit` `wit` | |
| `DB_SSLMODE` | `disable` | `require` in production |
| `HTTP_PORT` | `8080` | |
| `JWT_SECRET` | — | **Required.** The server exits without it. `openssl rand -base64 48` |
| `JWT_TTL` | `24h` | Go duration. Longer means a stolen token works longer |
| `CORS_ORIGINS` | dev + preview origins | A wrong value fails silently in the browser, not the log |
| `APP_BASE_URL` | `http://localhost:5173` | Where verification emails point — **not** the API's own address |
| `BOOTSTRAP_ADMIN_PASSWORD` | — | **Set in production.** Rotates the seeded admin, whose password is published here |
| `SMTP_HOST` … `SMTP_FROM` | — | **Set in production.** Empty means verification links go to the log, not to users |
| `AUTH_RATE_IP` `AUTH_RATE_ACCOUNT` | `10` `5` | Auth attempts per minute. Raise the first behind a shared NAT |
| `UPLOAD_DIR` | `./uploads` | Not disposable; mount a volume |
| `MAX_UPLOAD_MB` | `25` | Larger uploads get a 413 |

**Frontend** — [`.env.example`](.env.example)

| Variable | Default | Notes |
| --- | --- | --- |
| `VITE_API_URL` | `http://localhost:8080` | Baked in at **build** time. `/api` in production |

Only `VITE_`-prefixed variables reach the browser, and everything carrying that
prefix is compiled into a public bundle — never put a secret in the frontend
`.env`.

Open <http://localhost:5173> and sign in with any account below. The API
reference is at <http://localhost:8080/docs>.

## Demo accounts

**Local development only**, and no longer seeded automatically — migration
`000009` removes them, because all six were once found live in production with
these published passwords, two of them admins. Bring them back for local work:

```bash
cd backend && make seed-demo
```

The target also marks them verified. Migrations `000003`/`000006` predate
`000007`, so a plain re-insert leaves `email_verified_at` empty and every
account is refused at login — and nobody can click a verification link for an
address that only exists in a seed.

| Email | Password | Role |
| --- | --- | --- |
| `admin@wit.id` | `admin1234` | Admin |
| `editor@wit.id` | `editor1234` | Editor |
| `viewer@wit.id` | `viewer1234` | Viewer |
| `lead-admin@wit.id` | `wit-admin-1234` | Admin |
| `lead-editor@wit.id` | `wit-editor-1234` | Editor |
| `lead-viewer@wit.id` | `wit-viewer-1234` | Viewer |

| Role | Can do |
| --- | --- |
| `admin` | Everything, including managing users |
| `editor` | Create, edit and delete decks; upload files |
| `viewer` | Browse, and manage their own library |

Anyone can also **register**, which creates an unverified `viewer` and emails a
link. Role is never read from the request body — an unauthenticated caller
choosing their own role would be a straight privilege escalation.

---

## How it fits together

The backend follows Clean Architecture: the dependency rule points **inward**,
and the domain layer has zero framework imports.

```
cmd/api/main.go          composition root — config → pool → repos → usecases → handlers
   │
   ├── delivery/http     chi router, DTOs, JWT middleware, handlers
   ├── usecase           business rules; depends only on domain interfaces
   ├── domain            entities + repository interfaces; no imports
   └── repository/postgres, storage/local, mailer/log
```

The frontend is **backend-primary** — the catalog, users and view counts all
come from the API. Only three things live in the browser: the JWT, a mirror of
viewing progress (synced to the server when signed in), and guests' favourites.

### What is deliberately *not* shared

Two pairs look similar and are kept apart on purpose:

- **`viewCount` vs viewing progress.** The first is a public popularity counter
  anyone can increment, including signed-out visitors. The second is private
  per-user history. Folding them together would either leak someone's history
  into a public number or make that number useless for ranking.
- **Verification vs `status`.** `status` is admin-managed
  (active/invited/suspended); email verification is a separate column. Merging
  them would mean suspending an account also destroys its verification.

---

## Database

Eight migrations, applied with `make migrate-up`.

| Migration | What it adds |
| --- | --- |
| `000001_init` | `users`, `decks`, the seed admin |
| `000002_seed_catalog` | ~23 source-based decks |
| `000003_seed_demo_accounts` | editor + viewer demo accounts |
| `000004_favorites` | "My List", per user |
| `000005_deck_indexes` | `created_at` sort index + trigram search indexes |
| `000006_seed_team_accounts` | the three `lead-*` accounts |
| `000007_email_verification` | `email_verified_at` + hashed token table |
| `000008_viewing_progress` | per-user resume positions |

Every table referencing `users` or `decks` cascades on delete, so removing
either cleans up after itself.

`000005` is worth knowing about: `created_at` had no index although every list
query sorts by it, and search used a leading-wildcard `ILIKE` that can never use
a btree. At 61k rows, measured with `EXPLAIN (ANALYZE)`:

| Query | Before | After |
| --- | --- | --- |
| `ORDER BY created_at DESC LIMIT 50` | 13.7 ms, seq scan | **0.04 ms**, index scan |
| `title ILIKE '%q%'` | 9.5 ms, seq scan | **0.06 ms**, trigram bitmap |

---

## API

Base URL in development: `http://localhost:8080`.

### Authentication

`POST /auth/login` returns a JWT (HS256, 24h by default — `JWT_TTL`). Send it as
`Authorization: Bearer <token>`.

```bash
TOKEN=$(curl -s localhost:8080/auth/login -H 'Content-Type: application/json' \
  -d '{"email":"admin@wit.id","password":"admin1234"}' \
  | python3 -c 'import json,sys;print(json.load(sys.stdin)["token"])')
```

A wrong password, an unknown email and a suspended account all return the same
401 — telling them apart would confirm which addresses have accounts. An
unverified account is the one exception: it gets code `email_not_verified`,
checked *after* the password, so it still reveals nothing. Clients turn that
into "check your inbox" rather than "wrong password".

### Errors

One envelope everywhere, so clients branch on `code` and never parse prose:

```json
{ "error": { "code": "not_found", "message": "deck not found" } }
```

| `code` | Status | Meaning |
| --- | --- | --- |
| `invalid_input` | 400 | Malformed body, bad UUID, failed validation |
| `unauthorized` | 401 | Missing, malformed, or expired token |
| `email_not_verified` | 401 | Correct password, address not yet confirmed |
| `forbidden` | 403 | Authenticated, but the role isn't allowed |
| `not_found` | 404 | No such resource |
| `conflict` | 409 | Email already registered |
| `internal` | 500 | Unexpected server-side failure |

`message` is written for developers. Render your own copy keyed off `code` — the
frontend does this in [`src/lib/errors.js`](src/lib/errors.js).

### Paging

`GET /decks` is **always paged**. Omitting `limit` applies the default of 50
rather than returning the catalog; the ceiling is 200, and larger values are
clamped rather than rejected. The body stays a plain array; metadata rides in
headers:

| Header | Meaning |
| --- | --- |
| `X-Total-Count` | Rows matching the filter, ignoring paging |
| `X-Limit` | Page size actually applied, after clamping |
| `X-Offset` | Offset echoed back |

They are listed in the CORS `Access-Control-Expose-Headers`; a browser hides
response headers from JavaScript otherwise.

Every ordering is tie-broken by `id`. Without that, rows sharing a sort key can
reorder between pages and a paging client silently skips or repeats them.

### Endpoints

27 operations. Full parameters and status codes in
[`openapi.yaml`](backend/docs/openapi.yaml) or at `/docs`.

| Method | Path | Auth |
| --- | --- | --- |
| `GET` | `/healthz` | public |
| `GET` | `/docs`, `/openapi.yaml` | public |
| `POST` | `/auth/login` | public |
| `POST` | `/auth/register` · `/auth/verify` · `/auth/resend-verification` | public |
| `GET` | `/decks` · `/decks/stats` | signed in |
| `GET` | `/decks/{id}` · `/decks/by-slug/{slug}` | public (share links) |
| `POST` | `/decks/{id}/views` | public |
| `POST` `PUT` `DELETE` | `/decks` · `/decks/{id}` | admin, editor |
| `GET` | `/users` · `/users/{id}` | public |
| `POST` `PUT` `DELETE` | `/users` · `/users/{id}` | admin |
| `GET` | `/me/decks` | signed in |
| `GET` `PUT` `DELETE` | `/favorites` · `/favorites/{deckId}` | signed in |
| `GET` `PUT` `DELETE` | `/progress` · `/progress/{deckId}` | signed in |
| `POST` | `/uploads` | admin, editor |
| `GET` | `/uploads/{path}` | signed link from the deck |

`/favorites` and `/progress` are always scoped to the token's user — there is no
way to read anyone else's.

Filters on `GET /decks`: `search`, `category`, `industry`, `sourceType`,
`featured`, `sort` (`newest`/`oldest`/`views`/`title`), `limit`, `offset`, and
`ids` for hydrating a known set without listing the catalog. Search treats `%`
and `_` literally — they are ILIKE wildcards, and passing them through meant a
search for `%` matched everything.

---

## W System sign-in

Optional single sign-on (OpenID Connect, authorization code + PKCE) next to the
password form. Set `OIDC_ISSUER`, `OIDC_CLIENT_ID`, `OIDC_CLIENT_SECRET` and
`OIDC_REDIRECT_URI` (all four, or none).

| In W System | Value |
| --- | --- |
| Launch URL | `https://<app-host>/auth/wsystem` |
| Redirect URI | `https://<app-host>/auth/wsystem/callback` |
| Open in W System OS | Window, with `WSYSTEM_OS_ORIGIN` set on the frontend |

- Accounts are matched on the id_token `sub`. On first sign-in an existing
  account with the same verified email is linked; otherwise a `viewer` is
  created. Roles and suspension are still managed here.
- Opening in a window needs this app on the same site as W System.
- W System deactivating someone stops SSO, not a password they already have
  here or a token already issued (`JWT_TTL`). Suspend the account for that.
- Behind the Compose nginx the redirect URI is at the site root. For local
  development it is `http://localhost:<APP_PORT>/auth/wsystem/callback`, with
  `APP_BASE_URL` pointing at the Vite server.

## Uploads

`multipart/form-data`, one `file` part, capped at 25 MB (`MAX_UPLOAD_MB`).
Allowed: `.pdf .mp4 .webm .mov .m4v .png .jpg .jpeg .gif .webp`.

```bash
curl -s localhost:8080/uploads -H "Authorization: Bearer $TOKEN" -F file=@deck.pdf
# {"url":"/uploads/8f14e45f-….pdf","name":"8f14e45f-….pdf","size":184320,…}
```

Five things protect this path:

- A stored file opens only through a **signed link** that expires within 48
  hours. The server sends one beside each stored path (`fileUrl`, `coverUrl`);
  the bare `/uploads/<name>` is a 403. Store the bare path, never the link.
- The stored name is a generated **UUID plus extension**. The client's filename
  never becomes part of the path, so it cannot traverse directories or overwrite
  an existing file.
- Files are served with **`X-Content-Type-Options: nosniff`**. Content-Type comes
  from the extension, so a `.pdf` holding HTML is labelled `application/pdf` —
  without nosniff a browser may ignore that, sniff the HTML and run its scripts
  against the API's own origin.
- **Empty uploads are rejected.** A 0-byte file produces a deck that can never
  render, and the failure would only surface later at playback.
- Traversal on download is a 404.

Persist the returned `url` — it is **server-relative**, so stored decks survive
an origin change. The frontend resolves it against the API base at render time.

### Uploading without the UI

Publishing a deck takes three calls — sign in, upload, create — and the middle
result has to be passed through verbatim. One command does all three:

```bash
cd backend
./scripts/upload-deck.sh slides.pdf --title "Q4 Review" --category iconic
make upload FILE=slides.pdf TITLE="Q4 Review"      # same thing
```

It points at `http://localhost:8080` as `admin@wit.id` unless told otherwise:

```bash
API=https://deckflix.wit.id/api EMAIL=editor@wit.id PASSWORD=… \
  ./scripts/upload-deck.sh demo.mp4
```

The source type is derived from the extension, so a `.mp4` becomes a video deck
and a `.pdf` a document one — get that wrong by hand and the deck plays as the
wrong thing. Afterwards it fetches the file back and reports the status: a deck
whose file 404s looks fine in the catalog until somebody opens it.

Unlike the Add-deck form, which only accepts PDFs, this takes anything the API
does.

---

## Testing

```bash
cd backend
make test        # unit tests
make docs        # spec matches the router — no database needed
make test-e2e    # real HTTP against a real database
make stress      # throughput + latency, doubles as a regression guard
npm run build    # frontend, from the repo root
```

`test/e2e` wires the same dependency graph as `cmd/api/main.go` and drives it
over `httptest` — no mocks. It is opt-in via `E2E_DATABASE_URL` so a plain
`go test ./...` skips it, and it **drops and recreates the schema on every run**:

> A skipped suite still prints `ok`. `go test ./...` reports `ok` for
> `test/e2e` and `test/stress` without having run either, which makes "all
> tests passed" from that command alone untrue. `make test-e2e` is the one
> that runs them, and CI runs it on every push — see
> [`docs/RELEASE_CHECKLIST.md`](docs/RELEASE_CHECKLIST.md).

The schema it builds is read from `backend/migrations/` in order rather than
from a list in the test file. The list drifted once — one migration behind,
which meant the suite was proving things about a schema production did not
have.

```bash
createdb wit_test && psql -d wit_test -c 'CREATE EXTENSION IF NOT EXISTS pgcrypto;'
make test-e2e    # targets $(DB_NAME)_test — never point this at a database you care about
```

`make docs` is what keeps the reference honest. It walks the chi router and
compares it to the spec in both directions — an undocumented route fails, so
does documentation for a route that no longer exists, and so does a dangling
`$ref`. It also fails by name if a handler is left nil, because an unmounted
route would otherwise pass the check by being absent.

### Indicative load

50 workers, 3s per scenario, local Postgres on an M-series laptop. All scenarios
0.00% errors; any scenario above 1% fails the build.

| Scenario | RPS | p50 | p99 |
| --- | ---: | --- | --- |
| `GET /healthz` | 110,600 | 0.3 ms | 1.7 ms |
| `GET /decks/{id}` | 48,000 | 1.0 ms | 1.8 ms |
| `GET /decks?category=` | 14,500 | 3.4 ms | 4.8 ms |
| `GET /decks` (full list) | 12,900 | 3.7 ms | 6.7 ms |
| mixed browse (80/15/5) | 14,900 | 3.5 ms | 7.6 ms |
| `POST /decks` | 15,800 | 3.1 ms | 7.2 ms |
| `POST /auth/login` | 159 | 60 ms | 111 ms |

`/auth/login` is ~700× slower than a read because bcrypt is doing its job.
Budget for it and cache the JWT client-side rather than "fixing" it.

At **47k decks**, `GET /decks` with no `?limit` costs the same as `?limit=50` —
0.017 MB per request either way. Before the default page size existed it was
25 MB at 34 req/s; the stress suite now fails if a no-limit response ever
exceeds 1 MB again.

---

## Deploying

The frontend needs `VITE_API_URL` at **build time** — it is baked into the
bundle, not read at runtime. The production deployment sets it to `/api` and
proxies same-origin, which is why the browser never sees a cross-origin call.

```bash
VITE_API_URL=/api npm run build
```

The backend needs `JWT_SECRET` and refuses to start without one — or with one
shorter than 32 characters, which is guessable offline from any token it ever
signs. `CORS_ORIGINS` must list the browser origins allowed to call it. Run
`make migrate-up` **before** deploying a build that depends on a new migration.

Four settings decide whether a deployment is actually safe, and the server tells
you at boot when they are missing:

| Setting | Without it |
| --- | --- |
| `BOOTSTRAP_ADMIN_PASSWORD` | The admin keeps the password published in migration `000001`. The log carries a `SECURITY WARNING` every boot |
| `SMTP_HOST` | Verification emails go to the server log. Nobody can finish signing up |
| `CORS_ORIGINS` | The browser blocks every call, with nothing in the server log to explain it |
| `APP_BASE_URL` | Verification links point at the recipient's own machine |

And one that no variable controls, because it lives in the database: the **Demo
Center PIN** ships as `1234`, hashed in migration `000017` and therefore public.
Change it from Settings → Master Data on a fresh deployment, before the site is
used. It is the gate in front of working credentials for client systems.

`/auth/*` is rate limited per address and per account. `/users` is admin-only —
it returns every account's email and role, which is the target list an attacker
wants before guessing anything.

Verification emails are printed to the server log by the development mailer, so
the flow works without SMTP credentials. Sending for real means writing another
`domain.Mailer` — nothing above that layer changes.

### Environments

Three tiers, and the only difference between the last two is where the images
come from — same compose shape, same nginx, same Postgres major.

| Tier | Host | Brought up with | Origin |
| --- | --- | --- | --- |
| Development | a developer's laptop | `npm run dev` + `go run ./cmd/api` | `:5173`, API on `:8080` |
| Staging | the same laptop | [`./staging/staging.sh up`](staging/staging.sh) | `:8081` |
| Production | the deploy host | `docker compose -f docker-compose.ghcr.yml up -d` | `https://paparan.reddie.id` |

Development is deliberately *not* containerised: Vite's HMR and `go run` are
what make the edit loop quick, and a container in the middle only slows it.
Staging exists to catch what that speed hides — nginx's MIME types, the `/api`
proxy, `VITE_API_URL=/api` baked at build time, and a real Postgres 16. Every
production bug this project has had so far lived in exactly that gap.

Staging builds from the working tree, production pulls tagged images that CI
already built. Nothing is ever built on the production host.

The staging script runs on the host rather than in Docker, because the machine
this project is developed on has no Docker daemon. It still closes the gap that
matters: a production build with `VITE_API_URL=/api`, nginx serving it with the
repo's own config, `/api` proxied to a second API process on its own database.
See [`docs/DEV_SETUP.md`](docs/DEV_SETUP.md).

### Releasing

```
branch ──▶ make test && make test-e2e && make docs   # gate
           npm test && npm run build
       ──▶ staging, opened and clicked through       # proof
       ──▶ PR ──▶ main                               # CI: tests, then :latest + :sha-<sha> to GHCR
       ──▶ tag vX.Y.Z                                # CI: :X.Y.Z, :X.Y (no "v")
       ──▶ production: IMAGE_TAG=X.Y.Z docker compose … up -d
```

CI runs that first line itself, and the image build `needs: test` — so nothing
reaches the registry, and therefore production, from a commit whose tests have
not passed. The full list is in
[`docs/RELEASE_CHECKLIST.md`](docs/RELEASE_CHECKLIST.md); the deploy itself is
in [`docs/DEPLOY.md`](docs/DEPLOY.md), and the backup to take before it in
[`docs/BACKUP.md`](docs/BACKUP.md).

Production pins `IMAGE_TAG` to a version rather than `latest`. A rollback is
then editing one variable and running `up -d` again, instead of finding out
which digest `latest` pointed at last Tuesday.

The git tag carries a `v` and the image tag does not — `docker/metadata-action`
strips it, which is the convention for image tags. So `git tag v0.1.0` produces
`ghcr.io/…:0.1.0`, and that is what goes in `IMAGE_TAG`.

`migrate` runs as its own service and the backend waits for it
(`service_completed_successfully`), so a deploy carrying a new migration applies
it before any request is served. A failed migration stops the deploy rather than
starting an API against a half-built schema.

The production host also needs a TLS terminator in front — the frontend
container serves plain HTTP on `8080` as an unprivileged user, by design, and
knows nothing about certificates. `APP_BASE_URL` and `CORS_ORIGINS` must both
name the public `https://` origin, not the container's port.
