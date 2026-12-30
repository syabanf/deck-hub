// API client for the WIT Go/Postgres backend.
//
// Backend-primary: the catalog, users, and view counts all come from here.
// This module owns the fetch wrapper, the typed endpoints, and the mapping
// between the backend deck shape ({source:{type,value}, viewCount, …}) and the
// richer shape the React UI renders (gradient, pattern, embeddable source, …).

import { loadAuth } from './storage.js'
import { detectVideo } from './video.js'

const BASE = import.meta.env?.VITE_API_URL || 'http://localhost:8080'

export class ApiError extends Error {
  constructor(code, message, status) {
    super(message)
    this.name = 'ApiError'
    this.code = code
    this.status = status
  }
}

// A request that never returns is worse than one that fails: the UI sits on a
// spinner forever. Cap every call so a hung server still produces an error the
// user can act on.
const TIMEOUT_MS = 15_000
const UPLOAD_TIMEOUT_MS = 120_000 // 25 MB over a slow uplink needs real headroom

// Lets the app react to an expired session once, centrally, instead of every
// caller having to recognise a 401.
let onAuthFailure = null
export const setAuthFailureHandler = (fn) => {
  onAuthFailure = fn
}

// fetch that turns "hung" into a real, catchable error.
async function fetchWithTimeout(url, options, ms) {
  const controller = new AbortController()
  const timer = setTimeout(() => controller.abort(), ms)
  try {
    return await fetch(url, { ...options, signal: controller.signal })
  } catch (err) {
    // An abort here is always ours — nothing else cancels these requests.
    if (err?.name === 'AbortError') {
      throw new ApiError('timeout', 'The server took too long to respond.')
    }
    throw new ApiError(
      'network',
      `Can't reach the WIT server at ${BASE}. Make sure the API is running.`,
    )
  } finally {
    clearTimeout(timer)
  }
}

// Worth retrying: the request never landed, or the server had a bad moment.
// A 4xx is a considered "no" — retrying just fails again more slowly.
const transient = (err) =>
  err?.code === 'network' || err?.code === 'timeout' || (err?.status >= 500 && err?.status < 600)

async function request(path, { method = 'GET', body, auth = false, retries, meta = false, headers: extra, credentials } = {}) {
  const headers = { ...extra }
  if (body !== undefined) headers['Content-Type'] = 'application/json'
  if (auth) {
    const token = loadAuth()?.token
    if (token) headers.Authorization = `Bearer ${token}`
  }

  // Only GETs retry by default. Replaying a POST could create the same deck
  // twice — a silent duplicate is worse than a visible error.
  const attempts = (retries ?? (method === 'GET' ? 2 : 0)) + 1

  let lastErr
  for (let attempt = 0; attempt < attempts; attempt++) {
    if (attempt > 0) {
      // Brief backoff: 300ms, then 900ms. Long enough for a restarting API to
      // come back, short enough that nobody thinks the app has frozen.
      await new Promise((r) => setTimeout(r, 300 * 3 ** (attempt - 1)))
    }

    try {
      const res = await fetchWithTimeout(
        `${BASE}${path}`,
        { credentials,
          method,
          headers,
          body: body !== undefined ? JSON.stringify(body) : undefined,
        },
        TIMEOUT_MS,
      )

      if (res.status === 204) return withMeta(null, res, meta)

      const text = await res.text()
      let data = null
      if (text) {
        try {
          data = JSON.parse(text)
        } catch {
          data = null
        }
      }

      if (!res.ok) {
        const code = data?.error?.code || 'error'
        const message = data?.error?.message || `Request failed (${res.status}).`
        const err = new ApiError(code, message, res.status)

        // An authenticated call rejected as 401 means the JWT lapsed. Tell the
        // app once so it can sign out cleanly; a failed login is the caller's
        // business, not a session expiry.
        //
        // The Demo Center PIN is the other exception, and it is why that code
        // exists: the token is fine, a second gate was not satisfied. Without
        // this, typing the PIN wrong signed the person out of the whole app.
        if (res.status === 401 && auth && code !== 'demo_pin_required') onAuthFailure?.(err)

        if (transient(err) && attempt < attempts - 1) {
          lastErr = err
          continue
        }
        throw err
      }
      return withMeta(data, res, meta)
    } catch (err) {
      if (transient(err) && attempt < attempts - 1) {
        lastErr = err
        continue
      }
      throw err
    }
  }
  throw lastErr
}

// When `meta` is set the caller wants the paging headers too, not just the body.
// X-Total-Count is only readable because the server lists it in CORS
// ExposedHeaders — without that the browser hides it and total would be null.
const withMeta = (data, res, meta) => {
  if (!meta) return data
  const num = (h) => {
    const v = res.headers.get(h)
    return v === null ? null : Number(v)
  }
  return { data, total: num('X-Total-Count'), limit: num('X-Limit'), offset: num('X-Offset') }
}

// Uploaded files come back as a server-relative path ("/uploads/<name>"); the
// browser needs it absolute against the API origin.
export const absoluteUrl = (p) => {
  if (!p) return p
  if (/^(https?:|data:|blob:)/i.test(p)) return p
  return `${BASE}${p.startsWith('/') ? '' : '/'}${p}`
}

// uploadFile POSTs a File to /uploads (multipart). Content-Type is left unset
// so the browser supplies the multipart boundary.
export async function uploadFile(file) {
  const form = new FormData()
  form.append('file', file)

  const headers = {}
  const token = loadAuth()?.token
  if (token) headers.Authorization = `Bearer ${token}`

  // No retry: re-sending a large file after a failure wastes the user's data
  // and the server rejects duplicates anyway.
  const res = await fetchWithTimeout(
    `${BASE}/uploads`,
    { method: 'POST', headers, body: form },
    UPLOAD_TIMEOUT_MS,
  )

  const text = await res.text()
  let data = null
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      data = null
    }
  }
  if (!res.ok) {
    const err = new ApiError(
      data?.error?.code || 'error',
      data?.error?.message || `Upload failed (${res.status}).`,
      res.status,
    )
    if (res.status === 401) onAuthFailure?.(err)
    throw err
  }
  // `path` is what gets persisted on the deck (origin-independent); `url` is
  // the signed, absolute form for immediate use in the browser.
  return { ...data, path: data.url, url: absoluteUrl(data.fileUrl || data.url) }
}

// ─────────────── Endpoints ───────────────

const demoPin = (pin) => (pin ? { 'X-Demo-Pin': pin } : {})

export const api = {
  // W System single sign-on. Start is a full-page navigation; the session call
  // collects the token, identified by the HttpOnly cookie the callback set.
  ssoStartUrl: `${BASE}/auth/wsystem`,
  ssoStatus: () => request('/auth/wsystem/status'),
  ssoSession: () => request('/auth/wsystem/session', { method: 'POST', credentials: 'include' }),

  login: (email, password) =>
    request('/auth/login', { method: 'POST', body: { email, password } }),

  // Self-service sign-up. Returns the pending user but no token — the account
  // cannot sign in until the address is verified.
  register: (name, email, password) =>
    request('/auth/register', { method: 'POST', body: { name, email, password } }),

  // Redeeming a token also signs the user in, so this returns { token, user }.
  verifyEmail: (token) =>
    request('/auth/verify', { method: 'POST', body: { token } }),

  resendVerification: (email) =>
    request('/auth/resend-verification', { method: 'POST', body: { email } }),

  // Every listing is paged. The server applies a default limit even when none
  // is given, so there is no longer a call that can pull the whole catalog.
  listDecks: (params = {}) => {
    const qs = new URLSearchParams()
    for (const [k, v] of Object.entries(params)) {
      if (v !== undefined && v !== null && v !== '') qs.set(k, v)
    }
    const q = qs.toString()
    return request(`/decks${q ? `?${q}` : ''}`, { auth: true, meta: true })
  },

  // Hydrate a known set of decks (favourites, continue-watching) without
  // listing the catalog. Capped server-side at the max page size.
  listDecksByIds: (ids) => {
    if (!ids?.length) return Promise.resolve({ data: [], total: 0 })
    return request(`/decks?ids=${ids.join(',')}&limit=200`, { auth: true, meta: true })
  },

  // One deck, by id. Public where the listing is not: this is what a ?deck=<id>
  // share link opens for a visitor with no account.
  getDeck: (id) => request(`/decks/${encodeURIComponent(id)}`),

  // Resolve a readable share link. Public, like fetching by id — the link is
  // the access. A slug the deck has since been renamed away from still
  // resolves, so a link sent months ago keeps opening.
  getDeckBySlug: (slug) => request(`/decks/by-slug/${encodeURIComponent(slug)}`),

  deckStats: () => request('/decks/stats', { auth: true }),
  createDeck: (deck) => request('/decks', { method: 'POST', body: deck, auth: true }),
  updateDeck: (id, patch) => request(`/decks/${id}`, { method: 'PUT', body: patch, auth: true }),
  deleteDeck: (id) => request(`/decks/${id}`, { method: 'DELETE', auth: true }),
  incrementViews: (id) => request(`/decks/${id}/views`, { method: 'POST' }),

  // auth: true is not optional — /users is admin-only. Without it the call goes
  // out unauthenticated, comes back 401, and the app reports it as an expired
  // session on the very screen you just signed in from.
  listUsers: () => request('/users', { auth: true }),
  createUser: (user) => request('/users', { method: 'POST', body: user, auth: true }),
  updateUser: (id, patch) => request(`/users/${id}`, { method: 'PUT', body: patch, auth: true }),
  deleteUser: (id) => request(`/users/${id}`, { method: 'DELETE', auth: true }),

  // Demo Center. Reading needs an account of any role — the rows carry working
  // passwords — and writing needs admin or editor.
  // The PIN travels in a header, not the query string: a query parameter ends
  // up in access logs and browser history, and this one guards a page of
  // credentials.
  listDemos: (pin, params = {}) => {
    const qs = new URLSearchParams()
    for (const [k, v] of Object.entries(params)) {
      if (v !== undefined && v !== null && v !== '') qs.set(k, v)
    }
    const q = qs.toString()
    return request(`/demos${q ? `?${q}` : ''}`, { auth: true, headers: demoPin(pin) })
  },
  createDemo: (pin, demo) =>
    request('/demos', { method: 'POST', body: demo, auth: true, headers: demoPin(pin) }),
  updateDemo: (pin, id, patch) =>
    request(`/demos/${id}`, { method: 'PUT', body: patch, auth: true, headers: demoPin(pin) }),
  deleteDemo: (pin, id) =>
    request(`/demos/${id}`, { method: 'DELETE', auth: true, headers: demoPin(pin) }),

  // Admin only, and write-only — the PIN is stored hashed, so it can be
  // replaced and never read back.
  setDemoPin: (pin) => request('/demos/pin', { method: 'PUT', body: { pin }, auth: true }),

  // API keys for external systems. Admin only.
  //
  // createApiKey is the only call that ever returns the key itself, in
  // `plaintextShownOnce`. Nothing stores it and no later read can produce it,
  // so a caller that drops that value has to issue a new key.
  listApiKeys: () => request('/api-keys', { auth: true }),
  createApiKey: (name) => request('/api-keys', { method: 'POST', body: { name }, auth: true }),
  revokeApiKey: (id) => request(`/api-keys/${id}`, { method: 'DELETE', auth: true }),

  // The activity log. Admin only, and paged like the catalog — it is the one
  // table that only grows.
  listAudit: (params = {}) => {
    const qs = new URLSearchParams()
    for (const [k, v] of Object.entries(params)) {
      if (v !== undefined && v !== null && v !== '') qs.set(k, v)
    }
    const q = qs.toString()
    return request(`/audit${q ? `?${q}` : ''}`, { auth: true, meta: true })
  },

  // The signed-in account's own record. Any role; /users is the admin path.
  getMe: () => request('/me', { auth: true }),
  // "My Library": what this account uploaded. Saved decks are listFavorites.
  listMyDecks: ({ limit, offset = 0 }) =>
    request(`/me/decks?limit=${limit}&offset=${offset}`, { auth: true, meta: true }),
  changePassword: (currentPassword, newPassword) =>
    request('/me/password', { method: 'PUT', body: { currentPassword, newPassword }, auth: true }),

  // Settings — read by anyone (the navigation needs them before sign-in),
  // written by admins.
  getSettings: () => request('/settings'),
  updateSettings: (patch) => request('/settings', { method: 'PUT', body: patch, auth: true }),

  // Taxonomy — the master lists the catalog is browsed by. Reads are public;
  // writes are admin-only, so `auth: true` on all four.
  //
  // `activeOnly` is what browse screens want and the admin screen must not
  // pass: retiring a term you can no longer see is a one-way door.
  listTerms: (kind, { activeOnly = false } = {}) =>
    request(`/taxonomy/${kind}${activeOnly ? '?active=true' : ''}`),
  unknownTerms: (kind) => request(`/taxonomy/${kind}/unknown`),
  createTerm: (kind, term) =>
    request(`/taxonomy/${kind}`, { method: 'POST', body: term, auth: true }),
  updateTerm: (kind, slug, patch) =>
    request(`/taxonomy/${kind}/${slug}`, { method: 'PUT', body: patch, auth: true }),
  deleteTerm: (kind, slug) =>
    request(`/taxonomy/${kind}/${slug}`, { method: 'DELETE', auth: true }),

  // Viewing progress ("Continue watching") — private per-user history.
  listProgress: () => request('/progress', { auth: true }),
  saveProgress: (deckId, currentSlide, totalSlides) =>
    request(`/progress/${deckId}`, { method: 'PUT', body: { currentSlide, totalSlides }, auth: true }),

  // Favorites ("My List") — always scoped to the signed-in user.
  listFavorites: () => request('/favorites', { auth: true }),
  addFavorite: (deckId) => request(`/favorites/${deckId}`, { method: 'PUT', auth: true }),
  removeFavorite: (deckId) => request(`/favorites/${deckId}`, { method: 'DELETE', auth: true }),
}

// ─────────────── Deck shape mapping ───────────────

// Deterministic cover styling so backend decks (which store no gradient/pattern)
// still render as designed, and the same deck always looks the same.
const GRADIENTS = [
  { from: '#ff5f6d', to: '#ffc371', text: '#1a0d00' },
  { from: '#2b5876', to: '#4e4376', text: '#ffffff' },
  { from: '#0f9b8e', to: '#0b4d3f', text: '#ffffff' },
  { from: '#ff0844', to: '#ffb199', text: '#1a0008' },
  { from: '#7f00ff', to: '#e100ff', text: '#ffffff' },
  { from: '#f7971e', to: '#ffd200', text: '#1a0d00' },
  { from: '#00c6fb', to: '#005bea', text: '#ffffff' },
  { from: '#11998e', to: '#38ef7d', text: '#001a0d' },
  { from: '#232526', to: '#414345', text: '#ffffff' },
  { from: '#cb2d3e', to: '#ef473a', text: '#ffffff' },
  { from: '#0f2027', to: '#2c5364', text: '#ffffff' },
  { from: '#fa709a', to: '#fee140', text: '#1a0008' },
  { from: '#134e5e', to: '#71b280', text: '#ffffff' },
  { from: '#1f1c2c', to: '#928dab', text: '#ffffff' },
]
const PATTERNS = ['orbs', 'grid', 'wave', 'rays']

const hashString = (s) => {
  let h = 0
  for (let i = 0; i < s.length; i++) h = (h * 31 + s.charCodeAt(i)) >>> 0
  return h
}

// Map the backend {type,value} source to something the DeckPlayer/Cover can
// render. Backend types: gslides, embed, pdf, url, video.
// Note: this is lossy on purpose — `value` is rewritten for playback (a YouTube
// watch URL becomes an embed URL; a relative /uploads path becomes absolute).
// `raw`/`rawType` carry the untouched stored source alongside it, so anything
// that writes back (the edit form) can round-trip without persisting the
// playback form. Saving `value` would pin an upload to whatever origin the
// browser happened to use and replace canonical URLs with embed ones; saving
// `type` would flatten gslides/embed decks into plain 'url'.
//
// An uploaded file opens only through `fileUrl`, the signed link the server
// sends beside the stored path. `value` is built from that; `raw` never is, or
// an edit would save a signature that stops working in two days.
const normalizeSource = (src) => {
  const type = (src?.type || '').toLowerCase()
  const raw = src?.value || ''
  const link = absoluteUrl(src?.fileUrl || raw)

  if (type === 'video') {
    // Uploaded videos are a relative /uploads path; make it absolute first so
    // detectVideo can recognise it as a direct file.
    const info = detectVideo(link)
    if (info) return { type: 'video', value: info.embedUrl, raw, rawType: type, kind: info.kind, platform: info.platform }
    return { type: 'video', value: link, raw, rawType: type, kind: 'iframe' }
  }
  if (type === 'pdf') {
    // Uploaded/remote PDFs are fetched by pdf.js from their URL; legacy decks
    // may still carry inline base64.
    if (/^(https?:|\/)/i.test(raw)) return { type: 'pdf', value: link, raw, rawType: type, remote: true }
    return { type: 'pdf', value: raw, raw, rawType: type }
  }
  if (type === 'photos') {
    // A gallery's content is the image list, not this value — see the deck's
    // `images`. The value is the first photo, kept so anything that only wants
    // something to show has it without knowing the type exists.
    //
    // It has to be recognised here or it falls through to the iframe branch
    // below, and the player renders a photo deck as a web page.
    return { type: 'photos', value: link, raw, rawType: type }
  }
  // gslides / embed / url (and anything else) → iframe; UrlStage's toEmbedUrl
  // handles the Google-Slides conversion.
  return { type: 'url', value: link, raw, rawType: type || 'url' }
}

export const normalizeDeck = (d) => {
  const key = d.id || d.title || ''
  const h = hashString(key)
  return {
    ...d,
    tags: Array.isArray(d.tags) ? d.tags : [],
    gradient: GRADIENTS[h % GRADIENTS.length],
    pattern: PATTERNS[(h >> 4) % PATTERNS.length],
    // An uploaded cover wins; without one Cover falls back to its own artwork,
    // which is why coverImage is optional rather than required. Resolved
    // against the API base because the stored path is server-relative.
    image: d.coverImage ? absoluteUrl(d.coverUrl || d.coverImage) : d.image,
    source: normalizeSource(d.source),
    // Photos of a gallery deck, absolutised the same way the cover is: the
    // stored paths are server-relative and the app may be on another origin
    // in development.
    images: Array.isArray(d.images)
      ? d.images.map((img) => ({ ...img, url: absoluteUrl(img.fileUrl || img.url) }))
      : [],
  }
}

export const normalizeDecks = (list) => (Array.isArray(list) ? list.map(normalizeDeck) : [])

// Map an AddDeckModal deck (rich, client-side) → the backend createDeck body.
// Presentation-only fields (gradient, pattern, slidesCount) are dropped — the
// backend doesn't store them; they're re-derived on read.
export const toCreateRequest = (deck) => ({
  title: deck.title || '',
  // The readable share link. Sent even when empty, so the server does the
  // cleaning in one place rather than the form guessing at the rules.
  slug: deck.slug || '',
  subtitle: deck.subtitle || '',
  author: deck.author || '',
  year: Number(deck.year) || new Date().getFullYear(),
  // No default: 'mine' used to stand in here, and it is not a category any
  // list contains — every deck created that way was invisible to the filter
  // that should have found it. The form picks a real one.
  category: deck.category || '',
  industry: deck.industry || '',
  tags: Array.isArray(deck.tags) ? deck.tags : [],
  source: { type: deck.source?.type || 'url', value: deck.source?.value || '' },
  description: deck.description || '',
  coverImage: deck.coverImage || '',
  // Only for a photos deck; the API refuses them on any other type, which is
  // what keeps a stray list from being half-accepted.
  images: Array.isArray(deck.images) ? deck.images : undefined,
  featured: !!deck.featured,
})

// Map an edit-form patch → the backend PUT body.
//
// Only the keys actually present are sent. UpdateDeckInput fields are pointers,
// so anything omitted is left untouched server-side — which is what keeps an
// edit of, say, the title from rewriting the source. `source` is included only
// when the admin deliberately changed it, and always as the raw stored value.
export const toUpdateRequest = (patch) => {
  const body = {}
  if (patch.title !== undefined) body.title = patch.title
  // '' is a real value: it removes the readable link and hands the deck back
  // to its id. The names it has held stay claimed either way, so the links
  // already sent keep working.
  if (patch.slug !== undefined) body.slug = patch.slug
  if (patch.subtitle !== undefined) body.subtitle = patch.subtitle
  if (patch.author !== undefined) body.author = patch.author
  if (patch.year !== undefined) body.year = Number(patch.year) || new Date().getFullYear()
  if (patch.category !== undefined) body.category = patch.category
  if (patch.industry !== undefined) body.industry = patch.industry
  if (patch.tags !== undefined) body.tags = Array.isArray(patch.tags) ? patch.tags : []
  if (patch.description !== undefined) body.description = patch.description
  // '' is a real value here: it clears an uploaded cover and hands the deck
  // back to the generated artwork.
  if (patch.coverImage !== undefined) body.coverImage = patch.coverImage
  if (patch.featured !== undefined) body.featured = !!patch.featured
  // Replaces the whole gallery. Omitted leaves it alone, which is why this
  // is a presence check and not a truthiness one.
  if (patch.images !== undefined) body.images = patch.images
  if (patch.source !== undefined) {
    body.source = { type: patch.source.type || 'url', value: patch.source.value || '' }
  }
  return body
}

// Backend user createdAt is a full ISO timestamp; the UI shows a date.
export const normalizeUser = (u) => ({
  ...u,
  createdAt: typeof u.createdAt === 'string' ? u.createdAt.slice(0, 10) : u.createdAt,
})

export const normalizeUsers = (list) => (Array.isArray(list) ? list.map(normalizeUser) : [])
