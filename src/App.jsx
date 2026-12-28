import { useEffect, useMemo, useRef, useState, useCallback } from 'react'
import Wordmark from './components/Wordmark.jsx'
import { useTaxonomy } from './lib/taxonomy.jsx'
import { clearDemoPin } from './lib/demoPin.js'
import { sharedDeckRef, syncDeckUrl } from './lib/share.js'
import {
  api,
  normalizeDecks,
  normalizeDeck,
  normalizeUsers,
  normalizeUser,
  toCreateRequest,
  toUpdateRequest,
  setAuthFailureHandler,
} from './lib/api.js'
import { errorToast, humanizeError, isSessionExpired } from './lib/errors.js'
import { useOnline } from './lib/useOnline.js'
import {
  loadHistory, loadAuth, saveAuth, clearAuth, hasSeenTour, markTourSeen,
  setProgressRecorder, mergeRemoteHistory,
} from './lib/storage.js'
import { loadLocalFavorites, saveLocalFavorites } from './lib/favorites.js'
import { FavoritesProvider } from './lib/favoritesContext.jsx'
import { withPageFade } from './lib/pageFade.js'
import { useSwipe } from './lib/useSwipe.js'
import Navbar from './components/Navbar.jsx'
import MobileNav from './components/MobileNav.jsx'
import Hero from './components/Hero.jsx'
import Row from './components/Row.jsx'
import TopTenRow from './components/TopTenRow.jsx'
import { withWinning } from './lib/winning.js'
import CategoryView from './components/CategoryView.jsx'
import DetailsModal from './components/DetailsModal.jsx'
import DeckPlayer from './components/DeckPlayer.jsx'
import AddDeckModal from './components/AddDeckModal.jsx'
import EditDeckModal from './components/EditDeckModal.jsx'
import Cover from './components/Cover.jsx'
import DeckFilters, { useDeckFilters } from './components/DeckFilters.jsx'
import Toast from './components/Toast.jsx'
import SearchModal from './components/SearchModal.jsx'
import IndustriesPage from './components/IndustriesPage.jsx'
import OfflineBanner from './components/OfflineBanner.jsx'
import LoadMore from './components/LoadMore.jsx'
import LoginPage from './components/LoginPage.jsx'
import SsoError from './components/SsoError.jsx'
import SharedDeckPage from './components/SharedDeckPage.jsx'
import VerifyPage from './components/VerifyPage.jsx'
import ConfirmDialog from './components/ConfirmDialog.jsx'
import DemoCenter from './components/DemoCenter.jsx'
import SettingsPage from './components/SettingsPage.jsx'
import DemoWizard from './components/DemoWizard.jsx'
import AutoDemo from './components/AutoDemo.jsx'

// Left/right order for swiping between browse sections on touch devices.
// Settings is intentionally excluded — it's reached by tap, not by swiping.
// Sections a swipe steps through, and — via pageQuery below — the set of
// values that count as a browsable category at all. It used to be this list,
// hardcoded, which meant a category added in Master Data had no page: the
// listing query returned null and its grid stayed empty for good.
const APP_SECTIONS_BEFORE = ['home']
const APP_SECTIONS_AFTER = ['industries', 'mine']
const swipeSections = (categoryIds) => [
  ...APP_SECTIONS_BEFORE,
  ...categoryIds,
  ...APP_SECTIONS_AFTER,
]

// Bounded fetch sizes. The home page needs a handful of decks per row, not the
// catalog — at 73k decks the old unbounded fetch was 25 MB.
const HOME_ROW_LIMIT = 20
const PAGE_SIZE = 50

// One page of whatever the browse area is showing. My Library has its own
// endpoint: whose uploads they are comes from the token, not from a parameter.
const fetchPage = ({ uploads, ...query }, paging) =>
  uploads ? api.listMyDecks(paging) : api.listDecks({ ...query, ...paging })

// Merge freshly fetched decks into the working set, de-duped by id and with the
// newest copy winning. Every screen reads from this one cache.
const mergeById = (prev, incoming) => {
  const byId = new Map(prev.map((d) => [d.id, d]))
  for (const d of incoming) byId.set(d.id, d)
  return [...byId.values()]
}

const matchesQuery = (deck, q) => {
  if (!q) return true
  const s = q.toLowerCase()
  return (
    deck.title.toLowerCase().includes(s) ||
    (deck.subtitle || '').toLowerCase().includes(s) ||
    (deck.author || '').toLowerCase().includes(s) ||
    (deck.description || '').toLowerCase().includes(s) ||
    (deck.tags || []).some((t) => t.toLowerCase().includes(s))
  )
}

export default function App() {
  const { categories, industries } = useTaxonomy()
  // A link shared with a client has to open the deck, not a sign-in form.
  // Reads are public at the API already, so the link is the access — which is
  // what the share menu says on it.
  //
  // It is access to that one deck, though, and nothing more. This used to mint
  // a guest session, which rendered the entire application around the player:
  // close the deck and a stranger was standing in the dashboard, free to browse
  // everything the company had ever published. A link to one deck now opens one
  // deck, in SharedDeckPage, which has no way into the rest of the app.
  //
  // Either form of link: /d/<name> or ?deck=<id>. Read once, at mount, so a
  // later address-bar rewrite cannot re-trigger it.
  const [sharedRef] = useState(() => sharedDeckRef())
  // Set when someone on the shared page asks to sign in, so the link stops
  // short-circuiting the login screen.
  const [leftShared, setLeftShared] = useState(false)
  const [user, setUser] = useState(() => loadAuth())
  const [decks, setDecks] = useState([])
  const [users, setUsers] = useState([])
  const [status, setStatus] = useState('loading') // 'loading' | 'ready' | 'error'
  const [error, setError] = useState(null)
  const [history, setHistory] = useState(() => loadHistory())
  const [query, setQuery] = useState('')
  const [activeCategory, setActiveCategory] = useState('home')
  const [detailsDeck, setDetailsDeck] = useState(null)
  const [playing, setPlaying] = useState(null) // { deck, startIndex }
  // The deck waiting on a confirmation. Declared here with the rest of the
  // state: below the sign-in early return it would be a hook that only exists
  // for signed-in renders, and React counts them.
  const [pendingRemoval, setPendingRemoval] = useState(null)
  const [addOpen, setAddOpen] = useState(false)
  // The deck currently open in the editor, plus its in-flight save state.
  const [editingDeck, setEditingDeck] = useState(null)
  const [editSaving, setEditSaving] = useState(false)
  const [editError, setEditError] = useState(null)
  const [searchModalOpen, setSearchModalOpen] = useState(false)
  const [toast, setToast] = useState(null)
  const [activeIndustry, setActiveIndustry] = useState(null)
  const [tourOpen, setTourOpen] = useState(false)
  const [demoOpen, setDemoOpen] = useState(false)
  // Survives the sign-out that unmounts the whole signed-in tree (toast included),
  // so the login screen can explain why the person is suddenly back here.
  const [signedOutReason, setSignedOutReason] = useState(null)
  // The app has no router, so the verification link's path is read straight off
  // the URL. Held in state so leaving the page doesn't need a reload.
  const [verifyToken, setVerifyToken] = useState(() =>
    window.location.pathname === '/verify'
      ? new URLSearchParams(window.location.search).get('token') || ''
      : null,
  )
  // Back from W System: ?sso=done or ?sso_error=<reason>.
  const [sso, setSso] = useState(() => {
    const q = new URLSearchParams(window.location.search)
    if (q.get('sso_error')) return { error: q.get('sso_error') }
    return q.get('sso') === 'done' ? { pending: true } : null
  })
  const ssoCollected = useRef(false)
  // Catalog aggregates (counts per category/industry) come from the server now;
  // they used to be derived by counting a full in-memory catalog.
  const [stats, setStats] = useState(null)
  const [heroId, setHeroId] = useState(null)
  const [topTenIds, setTopTenIds] = useState([])
  // The current category/search listing: which ids, how many exist, and whether
  // another page is being fetched.
  const [page, setPage] = useState({ key: null, ids: [], total: 0, loading: false })
  // The admin catalog table pages independently of the browse listings.
  const [adminFilters, setAdminFilters] = useState({ search: '', category: 'all', industry: 'all', source: 'all' })
  const [adminPage, setAdminPage] = useState({ key: null, ids: [], total: 0, loading: false })
  // Ordered newest-first; the source of truth for "My List".
  const [favoriteIds, setFavoriteIds] = useState(() => loadLocalFavorites())

  const canEdit = !!user && (user.role === 'admin' || user.role === 'editor')
  const isAdmin = !!user && user.role === 'admin'
  // Favorites live on the server. localStorage is the pre-response render
  // source, not a separate store for anyone.
  const favBackend = !!user && !!user.token
  const favSet = useMemo(() => new Set(favoriteIds), [favoriteIds])
  const online = useOnline()

  // The JWT lasts 24h, so a tab left open overnight wakes up holding a dead
  // token: the UI still looks signed in while every action fails. Catch the
  // first 401 centrally, sign out, and say why — instead of letting the person
  // retry into an error again and again.
  useEffect(() => {
    setAuthFailureHandler(() => {
      clearAuth()
      setUser(null)
      // A toast is no good here: setUser(null) swaps the whole tree for the
      // login screen, taking the toast with it. Hand the reason to LoginPage.
      setSignedOutReason(humanizeError({ code: 'unauthorized', status: 401 }))
    })
    return () => setAuthFailureHandler(null)
  }, [])

  // Drop ?sso from the address bar, then collect the token once — the ref keeps
  // StrictMode's second effect run from spending the handoff twice.
  useEffect(() => {
    if (!sso || ssoCollected.current) return
    ssoCollected.current = true
    window.history.replaceState({}, '', window.location.pathname)
    if (!sso.pending) return
    api.ssoSession().then(
      ({ token, user: profile }) => {
        const auth = { ...profile, token, since: Date.now() }
        saveAuth(auth)
        setUser(auth)
        setSso(null)
      },
      () => setSso({ error: 'failed' }),
    )
  }, [sso])

  // Load the catalog + team directory from the backend once signed in.
  // The home screen is assembled from several small, bounded requests instead
  // of one that returned the entire catalog: the hero, the top ten, and one
  // short row per category. Together they fetch on the order of a hundred rows
  // regardless of how large the catalog grows.
  const loadData = useCallback(async () => {
    setStatus('loading')
    setError(null)
    try {
      // The user directory is admin-only, and it sits in the same Promise.all as
      // the catalog — so for anyone else a 403 here would fail the whole load and
      // show the error screen instead of the app. Only ask when it's allowed.
      const wantsUsers = !!user && user.role === 'admin'

      const [statsRes, heroRes, topRes, userList, ...rowRes] = await Promise.all([
        api.deckStats(),
        api.listDecks({ featured: 'true', limit: 1 }),
        api.listDecks({ sort: 'views', limit: 10 }),
        wantsUsers ? api.listUsers() : Promise.resolve([]),
        ...categories.map((c) => api.listDecks({ category: c.id, limit: HOME_ROW_LIMIT })),
      ])

      const hero = normalizeDecks(heroRes.data || [])
      const top = normalizeDecks(topRes.data || [])
      const rows = rowRes.flatMap((r) => normalizeDecks(r.data || []))

      setStats(statsRes)
      setHeroId(hero[0]?.id ?? null)
      setTopTenIds(top.map((d) => d.id))
      setDecks(mergeById([], [...hero, ...top, ...rows]))
      setUsers(normalizeUsers(userList))
      setStatus('ready')
    } catch (e) {
      setError(e)
      setStatus('error')
    }
  // user matters: whether the directory is fetched depends on their role.
  // categories matters too: this fetches one row per category, so the home page
  // would keep the compiled-in six after the real list arrives.
  }, [user, categories])

  // Counts live on the server now, so any mutation that changes them needs a
  // refresh — otherwise the admin summary drifts from the catalog.
  //
  // Must stay above the early returns below: it's a hook, and React requires
  // the same hooks to run in the same order on every render.
  const refreshStats = useCallback(() => {
    api.deckStats().then(setStats).catch(() => {})
  }, [])

  useEffect(() => {
    if (user) loadData()
  }, [user, loadData])

  // Show the product tour once, the first time someone lands inside the app.
  useEffect(() => {
    if (user && status === 'ready' && !hasSeenTour()) setTourOpen(true)
  }, [user, status])

  const closeTour = useCallback(() => {
    setTourOpen(false)
    markTourSeen()
  }, [])

  // Swipe left/right to step between browse sections. The `ignore` selector
  // means a swipe that starts on a row carousel scrolls the row instead.
  const navigateSection = (dir) => {
    if (query.trim() || activeIndustry) return // not while searching/filtering
    const sections = swipeSections(categories.map((c) => c.id))
    const i = sections.indexOf(activeCategory)
    if (i < 0) return
    const j = i + dir
    if (j < 0 || j >= sections.length) return
    withPageFade(() => {
      setActiveCategory(sections[j])
      setQuery('')
    }, contentEl.current)
  }
  const swipeRef = useSwipe({
    onLeft: () => navigateSection(1),
    onRight: () => navigateSection(-1),
    ignore: '.scroll-snap-x, input, textarea, select, [data-no-swipe]',
  })
  // useSwipe hands back a callback ref, which has no `.current` to read the
  // node from — the fade needs the element itself, so keep our own alongside.
  const contentEl = useRef(null)
  const contentRef = useCallback(
    (node) => {
      contentEl.current = node
      swipeRef(node)
    },
    [swipeRef],
  )

  // Route progress writes to the backend while signed in.
  useEffect(() => {
    if (!favBackend) {
      setProgressRecorder(null)
      return
    }
    setProgressRecorder((deckId, currentSlide, totalSlides) => {
      // Non-fatal: the local copy already holds the position, so a failed ping
      // costs a slightly stale resume point and nothing else.
      api.saveProgress(deckId, currentSlide, totalSlides).catch(() => {})
    })
    return () => setProgressRecorder(null)
  }, [favBackend, user])

  // Pull the account's "Continue watching" on sign-in, so the shelf follows the
  // user rather than the browser.
  useEffect(() => {
    if (!favBackend) return
    let cancelled = false
    api
      .listProgress()
      .then((res) => {
        if (!cancelled) setHistory(mergeRemoteHistory(res?.items || []))
      })
      .catch(() => {}) // non-fatal; the local shelf still renders
    return () => {
      cancelled = true
    }
  }, [favBackend, user])

  // Pull the signed-in user's favorites from the backend.
  useEffect(() => {
    if (!favBackend) return
    let cancelled = false
    api
      .listFavorites()
      .then((res) => {
        if (!cancelled) setFavoriteIds(res?.deckIds || [])
      })
      .catch(() => {}) // non-fatal; favorites just stay empty
    return () => {
      cancelled = true
    }
  }, [favBackend, user])

  useEffect(() => {
    if (!playing) setHistory(loadHistory())
  }, [playing])

  // Favourites and continue-watching are lists of ids. Previously the deck
  // behind each id was already in memory because everything was; now they are
  // fetched explicitly — but only the ones not already cached.
  useEffect(() => {
    if (status !== 'ready') return
    const wanted = new Set([...favoriteIds, ...Object.values(history).map((h) => h.deckId)])
    const missing = [...wanted].filter((id) => id && !byId.has(id))
    if (missing.length === 0) return

    let cancelled = false
    api
      .listDecksByIds(missing.slice(0, 200))
      .then((res) => {
        if (!cancelled && res?.data?.length) {
          setDecks((prev) => mergeById(prev, normalizeDecks(res.data)))
        }
      })
      .catch(() => {}) // non-fatal: those rows just stay out of the rail
    return () => {
      cancelled = true
    }
    // byId is intentionally omitted: it changes on every merge, and including
    // it would re-run this effect in a loop.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [favoriteIds, history, status])

  // The catch-all for section changes that do not go through a fade — signing
  // out, and searching from the details modal. Navigations scroll inside
  // withPageFade, synchronously with the state change.
  useEffect(() => {
    window.scrollTo({ top: 0, behavior: 'instant' })
  }, [activeCategory])

  // Open the deck a shared link names. Fetched rather than looked up in the
  // catalog: the link may point at a deck no home row happens to carry.
  const openedShared = useRef(false)
  useEffect(() => {
    if (!sharedRef || openedShared.current || status !== 'ready') return
    openedShared.current = true
    // A named link and an id link are different endpoints, so which one was
    // followed decides the request. Both answer with one deck.
    const fetchShared = sharedRef.slug
      ? api.getDeckBySlug(sharedRef.slug).then((deck) => ({ data: [deck] }))
      : api.listDecksByIds([sharedRef.id])
    fetchShared
      .then((res) => {
        const [deck] = normalizeDecks(res.data || [])
        if (deck) setPlaying({ deck, startIndex: 0 })
        else setToast({ type: 'error', title: 'That deck is gone', message: 'The link points at a deck that no longer exists.' })
      })
      .catch(() => {
        setToast({ type: 'error', title: "Couldn't open that deck", message: 'The link looks right, but the catalog did not answer.' })
      })
  }, [sharedRef, status])

  // Keep the address bar on whatever is open, so copying from the browser
  // gives the same link the share menu does.
  //
  // Only once there is somebody signed in. These hooks still run on the render
  // that hands a visitor SharedDeckPage instead of the app, and with nothing
  // open this would strip ?deck= from the address bar — so the link worked
  // until the visitor pressed reload, and then dropped them on a sign-in form.
  useEffect(() => {
    if (!user) return
    syncDeckUrl(playing?.deck || detailsDeck || null)
  }, [playing, detailsDeck, user])

  const byId = useMemo(() => new Map(decks.map((d) => [d.id, d])), [decks])

  // The hero and the top ten are chosen by the server (featured flag, view
  // count). Re-deriving them from the cache would rank only the decks that
  // happen to be loaded.
  const featuredDeck = useMemo(
    () => (heroId && byId.get(heroId)) || decks[0],
    [heroId, byId, decks],
  )

  const continueWatching = useMemo(() => {
    const entries = Object.values(history)
      .filter((h) => h.currentSlide > 0 && h.currentSlide < (h.totalSlides || 1) - 1)
      .sort((a, b) => b.viewedAt - a.viewedAt)
      .slice(0, 10)
    return entries.map((h) => decks.find((d) => d.id === h.deckId)).filter(Boolean)
  }, [history, decks])

  const byCategory = useMemo(() => {
    const map = Object.fromEntries(categories.map((c) => [c.id, []]))
    for (const d of decks) {
      if (map[d.category]) map[d.category].push(d)
    }
    return map
  }, [decks, categories])

  const mostViewed = useMemo(
    () => topTenIds.map((id) => byId.get(id)).filter(Boolean),
    [topTenIds, byId],
  )

  // Which listing the browse area is showing. My List is excluded: it's
  // driven by the favourites list, not by a catalog query.
  const pageQuery = useMemo(() => {
    if (query.trim()) return { search: query.trim(), industry: activeIndustry || undefined }
    if (activeIndustry) return { industry: activeIndustry }
    // Any category Master Data knows about is browsable. Checking against the
    // list rather than a hardcoded set is what lets a new one have a page.
    if (categories.some((c) => c.id === activeCategory)) {
      return { category: activeCategory }
    }
    // The account's id is part of the key, so signing in as somebody else
    // refetches instead of reusing the last person's list.
    if (activeCategory === 'uploads') return { uploads: user?.id || user?.email }
    return null
  }, [query, activeIndustry, activeCategory, categories, user])

  const pageKey = pageQuery ? JSON.stringify(pageQuery) : null

  // Fetch the first page whenever the listing changes. Search is debounced so
  // typing doesn't fire a request per keystroke.
  useEffect(() => {
    if (status !== 'ready' || !pageQuery) {
      setPage((p) => (p.key === null ? p : { key: null, ids: [], total: 0, loading: false }))
      return
    }

    let cancelled = false
    setPage({ key: pageKey, ids: [], total: 0, loading: true })

    const t = setTimeout(() => {
      fetchPage(pageQuery, { limit: PAGE_SIZE, offset: 0 })
        .then((res) => {
          if (cancelled) return
          const fetched = normalizeDecks(res.data || [])
          setDecks((prev) => mergeById(prev, fetched))
          setPage({ key: pageKey, ids: fetched.map((d) => d.id), total: res.total ?? fetched.length, loading: false })
        })
        .catch((e) => {
          if (cancelled) return
          setPage({ key: pageKey, ids: [], total: 0, loading: false })
          setToast(errorToast(e, { action: 'load those decks' }))
        })
    }, pageQuery.search ? 250 : 0)

    return () => {
      cancelled = true
      clearTimeout(t)
    }
  }, [pageKey, status]) // eslint-disable-line react-hooks/exhaustive-deps

  // "Load more" appends the next page to the current listing.
  const loadMore = useCallback(() => {
    if (!pageQuery || page.loading || page.ids.length >= page.total) return
    setPage((p) => ({ ...p, loading: true }))
    fetchPage(pageQuery, { limit: PAGE_SIZE, offset: page.ids.length })
      .then((res) => {
        const fetched = normalizeDecks(res.data || [])
        setDecks((prev) => mergeById(prev, fetched))
        setPage((p) => ({
          ...p,
          // Guard against a page that arrives after the listing changed.
          ids: p.key === pageKey ? [...p.ids, ...fetched.map((d) => d.id)] : p.ids,
          total: res.total ?? p.total,
          loading: false,
        }))
      })
      .catch((e) => {
        setPage((p) => ({ ...p, loading: false }))
        setToast(errorToast(e, { action: 'load more decks' }))
      })
  }, [pageQuery, pageKey, page.loading, page.ids.length, page.total])

  // While a listing is loading, show what is already in memory for that
  // category rather than nothing.
  //
  // The fetch clears page.ids before it starts, and for one frame the grid
  // renders its empty state — "no decks here yet" — under the new heading.
  // Measured on a warm localhost it lasts about 15ms, which would be invisible
  // except that the view transition snapshots the new page in exactly that
  // frame. The cross-fade then plays from the old grid to an empty page, and
  // the real cards appear after it finishes.
  //
  // The decks are already loaded: the home rows fetch 20 per category at
  // startup, which is why navigating to Home never showed this. Only plain
  // category listings can be answered from memory — a search or an industry
  // filter has no cached equivalent, and there the empty frame is honest.
  const pageDecks = useMemo(() => {
    // Two frames have to be covered, and they need different tests. Straight
    // after the click the ids still belong to the page being left, so the new
    // heading would sit above the old page's cards; `page.key` catches that.
    // A moment later the effect clears the ids and sets the key to the new
    // listing, so the key matches while the grid is empty; only the emptiness
    // catches that one.
    const fresh = page.key === pageKey ? page.ids.map((id) => byId.get(id)).filter(Boolean) : []
    if (fresh.length) return fresh
    return pageQuery?.category ? byCategory[pageQuery.category] || [] : fresh
  }, [page.ids, page.key, pageKey, pageQuery, byId, byCategory])

  // ---- admin catalog table (Settings → Master Data) ----
  const isSettingsTab = activeCategory === 'settings'

  const adminQuery = useMemo(() => {
    const f = adminFilters
    return {
      search: f.search.trim() || undefined,
      category: f.category !== 'all' ? f.category : undefined,
      industry: f.industry !== 'all' ? f.industry : undefined,
      sourceType: f.source !== 'all' ? f.source : undefined,
    }
  }, [adminFilters])

  const adminKey = JSON.stringify(adminQuery)

  useEffect(() => {
    if (status !== 'ready' || !isSettingsTab) return
    let cancelled = false
    setAdminPage((p) => ({ ...p, key: adminKey, loading: true }))

    const t = setTimeout(() => {
      api
        .listDecks({ ...adminQuery, limit: PAGE_SIZE, offset: 0 })
        .then((res) => {
          if (cancelled) return
          const fetched = normalizeDecks(res.data || [])
          setDecks((prev) => mergeById(prev, fetched))
          setAdminPage({ key: adminKey, ids: fetched.map((d) => d.id), total: res.total ?? fetched.length, loading: false })
        })
        .catch((e) => {
          if (cancelled) return
          setAdminPage({ key: adminKey, ids: [], total: 0, loading: false })
          setToast(errorToast(e, { action: 'load the catalog' }))
        })
    }, adminQuery.search ? 250 : 0)

    return () => {
      cancelled = true
      clearTimeout(t)
    }
  }, [adminKey, isSettingsTab, status]) // eslint-disable-line react-hooks/exhaustive-deps

  const loadMoreAdmin = useCallback(() => {
    if (adminPage.loading || adminPage.ids.length >= adminPage.total) return
    setAdminPage((p) => ({ ...p, loading: true }))
    api
      .listDecks({ ...adminQuery, limit: PAGE_SIZE, offset: adminPage.ids.length })
      .then((res) => {
        const fetched = normalizeDecks(res.data || [])
        setDecks((prev) => mergeById(prev, fetched))
        setAdminPage((p) => ({
          ...p,
          ids: p.key === adminKey ? [...p.ids, ...fetched.map((d) => d.id)] : p.ids,
          total: res.total ?? p.total,
          loading: false,
        }))
      })
      .catch((e) => {
        setAdminPage((p) => ({ ...p, loading: false }))
        setToast(errorToast(e, { action: 'load more decks' }))
      })
  }, [adminQuery, adminKey, adminPage.loading, adminPage.ids.length, adminPage.total])

  const adminDecks = useMemo(
    () => adminPage.ids.map((id) => byId.get(id)).filter(Boolean),
    [adminPage.ids, byId],
  )

  // "My List" is the user's favorites, kept in favorite order.
  const myList = useMemo(
    () => favoriteIds.map((id) => byId.get(id)).filter(Boolean),
    [byId, favoriteIds],
  )

  // ─────────── Sign-in gate ───────────
  if (sso?.pending) return <LoadingScreen />
  if (sso?.error) return <SsoError reason={sso.error} onDone={() => setSso(null)} />
  // Before the login gate: someone arriving from their inbox clicked a link to
  // finish signing up, not to log in, so a sign-in form would be the wrong page.
  if (verifyToken !== null) {
    const leave = () => {
      // Drop ?token= from the address bar — it is single-use and already spent,
      // and leaving it there means a refresh reports a failure.
      window.history.replaceState({}, '', '/')
      setVerifyToken(null)
    }
    return (
      <VerifyPage
        token={verifyToken}
        onVerified={(profile) => {
          saveAuth(profile)
          leave()
          setUser(profile)
        }}
        onDone={leave}
      />
    )
  }

  // Before the sign-in screen: a shared link is meant to open without one.
  if (!user && sharedRef && !leftShared) {
    return <SharedDeckPage deckRef={sharedRef} onSignIn={() => setLeftShared(true)} />
  }

  if (!user) {
    return (
      <LoginPage
        notice={signedOutReason}
        onLogin={(profile) => {
          saveAuth(profile)
          setSignedOutReason(null)
          setUser(profile)
        }}
      />
    )
  }

  if (status === 'loading') return <LoadingScreen />
  if (status === 'error')
    return (
      <ErrorScreen
        error={error}
        onRetry={loadData}
        onSignOut={() => {
          clearAuth()
          setUser(null)
        }}
      />
    )

  const handleLogout = () => {
    clearAuth()
    // The PIN belongs to whoever typed it, not to the machine. Leaving it
    // behind let the next person to sign in walk straight into the Demo
    // Center without being asked.
    clearDemoPin()
    setUser(null)
    setActiveCategory('home')
    setQuery('')
    setActiveIndustry(null)
  }

  const filtered = (list) =>
    list.filter((d) => {
      if (!matchesQuery(d, query)) return false
      if (activeIndustry && d.industry !== activeIndustry) return false
      return true
    })

  const handlePlay = (deck, startIndex = 0) => {
    setDetailsDeck(null)
    setPlaying({ deck, startIndex })
    // Bump the backend view counter (fire-and-forget) and reflect it locally.
    api
      .incrementViews(deck.id)
      .then((updated) => {
        if (updated) {
          setDecks((prev) =>
            prev.map((d) => (d.id === updated.id ? { ...d, viewCount: updated.viewCount } : d)),
          )
        }
      })
      .catch(() => {})
  }

  const handleDetails = (deck) => setDetailsDeck(deck)

  // Toggle a deck in "My List". Optimistic, with a revert on API failure.
  const toggleFavorite = (deck) => {
    const id = deck.id
    const wasFav = favSet.has(id)
    const prev = favoriteIds
    const next = wasFav ? favoriteIds.filter((x) => x !== id) : [id, ...favoriteIds]
    setFavoriteIds(next)

    if (favBackend) {
      const call = wasFav ? api.removeFavorite(id) : api.addFavorite(id)
      call.catch((e) => {
        setFavoriteIds(prev) // revert
        setToast(errorToast(e, { action: 'update My List' }))
      })
    } else {
      saveLocalFavorites(next)
    }
  }

  const handleAdd = async (deck) => {
    setAddOpen(false)
    try {
      const created = await api.createDeck(toCreateRequest(deck))
      const nd = normalizeDeck(created)
      setDecks((prev) => [nd, ...prev])
      setAdminPage((p) => ({ ...p, ids: [nd.id, ...p.ids], total: p.total + 1 }))
      refreshStats()
      // My Library is a server listing, so an upload made while looking at it
      // has to be put there by hand. My List is left alone: it holds what the
      // person chose to save.
      if (pageQuery?.uploads) {
        setPage((p) => ({ ...p, ids: [nd.id, ...p.ids], total: p.total + 1 }))
      }
      setToast({
        title: 'Added to the catalog',
        message: `"${nd.title}" is live. Find it under My Library in your account menu.`,
        actionLabel: 'Open',
        onAction: () => handlePlay(nd),
      })
    } catch (e) {
      setToast(errorToast(e, { action: 'save this deck' }))
    }
  }

  const handleRemove = (deck) => {
    if (!canEdit) return
    setPendingRemoval(deck)
  }

  const removeDeck = async (deck) => {
    try {
      await api.deleteDeck(deck.id)
      setDecks((prev) => prev.filter((d) => d.id !== deck.id))
      // The paged listings hold ids, so they need pruning independently.
      setPage((p) => ({ ...p, ids: p.ids.filter((id) => id !== deck.id), total: Math.max(0, p.total - 1) }))
      setAdminPage((p) => ({ ...p, ids: p.ids.filter((id) => id !== deck.id), total: Math.max(0, p.total - 1) }))
      setTopTenIds((ids) => ids.filter((id) => id !== deck.id))
      refreshStats()
      setToast({ title: 'Deck removed', message: `"${deck.title}" is gone.` })
    } catch (e) {
      setToast(errorToast(e, { action: 'remove this deck' }))
    }
  }

  // Apply a partial edit. `patch` only carries fields the admin actually
  // changed, so untouched columns keep whatever the server has — see
  // toUpdateRequest.
  const handleSaveDeck = async (id, patch) => {
    setEditSaving(true)
    setEditError(null)
    try {
      const updated = await api.updateDeck(id, toUpdateRequest(patch))
      const nd = normalizeDeck(updated)
      setDecks((prev) => prev.map((d) => (d.id === nd.id ? nd : d)))
      // Keep an open details panel in sync rather than showing stale fields.
      setDetailsDeck((cur) => (cur && cur.id === nd.id ? nd : cur))
      setEditingDeck(null)
      refreshStats()
      setToast({ title: 'Deck updated', message: `"${nd.title}" is saved.` })
    } catch (e) {
      // Stay open with the error inline — closing would discard their edits.
      setEditError(humanizeError(e, { action: 'save those changes' }).message)
    } finally {
      setEditSaving(false)
    }
  }

  // Rename a deck's share link, from the share menu.
  //
  // Deliberately not routed through the edit form's save path: this is one
  // field, saved on its own, while a menu is open over the details panel. It
  // throws rather than toasting, because the editor that called it shows the
  // failure in place — next to the box the value is still sitting in.
  const renameDeckLink = async (slug) => {
    const updated = await api.updateDeck(detailsDeck.id, toUpdateRequest({ slug }))
    const nd = normalizeDeck(updated)
    setDecks((prev) => prev.map((d) => (d.id === nd.id ? nd : d)))
    // The share menu builds every link from this object, so it has to be the
    // new one — otherwise Copy would hand over the name that was just replaced.
    setDetailsDeck((cur) => (cur && cur.id === nd.id ? nd : cur))
    return nd
  }

  // Mark or unmark a Winning Product, from the details panel.
  const setWinning = async (deck, on) => {
    try {
      const updated = await api.updateDeck(deck.id, toUpdateRequest({ tags: withWinning(deck.tags, on) }))
      const nd = normalizeDeck(updated)
      setDecks((prev) => prev.map((d) => (d.id === nd.id ? nd : d)))
      setDetailsDeck((cur) => (cur && cur.id === nd.id ? nd : cur))
      setToast({
        title: on ? 'Added to Winning Product' : 'Removed from Winning Product',
        message: `"${nd.title}" is saved.`,
      })
    } catch (e) {
      setToast(errorToast(e, { action: 'update this deck' }))
    }
  }

  const handleAddUser = async (draft) => {
    try {
      const created = await api.createUser(draft)
      setUsers((prev) => [normalizeUser(created), ...prev])
      setToast({ title: 'User added', message: `${created.name} can now access WIT.` })
    } catch (e) {
      setToast(errorToast(e, { action: 'add that person' }))
    }
  }
  const handleUpdateUser = async (id, patch) => {
    try {
      const updated = await api.updateUser(id, patch)
      setUsers((prev) => prev.map((u) => (u.id === id ? normalizeUser(updated) : u)))
    } catch (e) {
      setToast(errorToast(e, { action: 'update that person' }))
    }
  }
  const handleRemoveUser = async (id) => {
    try {
      await api.deleteUser(id)
      setUsers((prev) => prev.filter((u) => u.id !== id))
    } catch (e) {
      setToast(errorToast(e, { action: 'remove that person' }))
    }
  }

  // Every navigation fades the content region and lands at the top of it.
  const goTo = (update) => withPageFade(update, contentEl.current)

  const isSearching = !!query.trim() || !!activeIndustry
  const isHome = activeCategory === 'home' && !isSearching
  const isSettings = activeCategory === 'settings'
  const isDemos = activeCategory === 'demos'
  const isIndustries = activeCategory === 'industries' && !isSearching
  const showCategory = !isHome && !isSearching && !isSettings && !isIndustries && !isDemos

  let body
  if (isSearching) {
    const industryLabel = activeIndustry
      ? industries.find((i) => i.id === activeIndustry)?.title
      : null
    body = (
      <SearchResults
        decks={pageDecks}
        total={page.total}
        loading={page.loading}
        onLoadMore={loadMore}
        onPlay={handlePlay}
        onDetails={handleDetails}
        query={query}
        industryLabel={industryLabel}
        onClearIndustry={() => setActiveIndustry(null)}
        onClearQuery={() => setQuery('')}
      />
    )
  } else if (isIndustries) {
    body = (
      <IndustriesPage
        counts={stats?.byIndustry}
        onPickIndustry={(id) => goTo(() => setActiveIndustry(id))}
      />
    )
  } else if (isSettings) {
    body = (
      <SettingsPage
        user={user}
        users={users}
        currentEmail={user?.email}
        canManageUsers={isAdmin}
        onAddUser={handleAddUser}
        onUpdateUser={handleUpdateUser}
        onRemoveUser={handleRemoveUser}
        manageProps={{
          decks: adminDecks,
          total: adminPage.total,
          loading: adminPage.loading,
          catalogStats: stats,
          filters: adminFilters,
          onFiltersChange: setAdminFilters,
          onLoadMore: loadMoreAdmin,
          canEdit,
          onAddClick: () => setAddOpen(true),
          onPlay: handlePlay,
          onDetails: handleDetails,
          onEdit: canEdit ? (deck) => { setEditError(null); setEditingDeck(deck) } : undefined,
          onRemove: canEdit ? handleRemove : undefined,
        }}
      />
    )
  } else if (isDemos) {
    body = <DemoCenter canEdit={canEdit} onNotify={setToast} />
  } else if (showCategory) {
    const isMyList = activeCategory === 'mine'
    body = (
      <CategoryView
        categoryId={activeCategory}
        decks={isMyList ? myList : pageDecks}
        total={isMyList ? myList.length : page.total}
        loading={isMyList ? false : page.loading}
        onLoadMore={isMyList ? undefined : loadMore}
        onPlay={handlePlay}
        onDetails={handleDetails}
        onRemove={canEdit ? handleRemove : undefined}
        onAddClick={() => setAddOpen(true)}
        onCategoryClick={(id) => goTo(() => setActiveCategory(id))}
        canEdit={canEdit}
      />
    )
  } else {
    body = (
      <HomeRows
        continueWatching={continueWatching}
        myList={myList}
        byCategory={byCategory}
        mostViewed={mostViewed}
        onPlay={handlePlay}
        onDetails={handleDetails}
        onRemove={canEdit ? handleRemove : undefined}
        onAddClick={() => setAddOpen(true)}
        onCategoryNav={(id) => goTo(() => setActiveCategory(id))}
        canEdit={canEdit}
      />
    )
  }

  return (
    <FavoritesProvider value={{ favSet, toggle: toggleFavorite }}>
    <div className="min-h-screen text-white pb-mobile-nav lg:pb-20">
      <Navbar
        user={user}
        canEdit={canEdit}
        onLogout={handleLogout}
        onAddClick={() => setAddOpen(true)}
        onSearchClick={() => setSearchModalOpen(true)}
        onOpenTour={() => setTourOpen(true)}
        onStartDemo={() => setDemoOpen(true)}
        activeCategory={activeCategory}
        onCategoryChange={(id) => goTo(() => {
          setActiveCategory(id)
          if (query) setQuery('')
        })}
      />

      {/* Named region for the View Transitions cross-fade — the navbar sits
          outside it so it stays anchored while the content swaps. Also the
          swipe surface for moving between sections on touch. */}
      <div className="view-content" ref={contentRef}>
        {isHome && featuredDeck && (
          <Hero
            deck={featuredDeck}
            onPlay={handlePlay}
            onDetails={handleDetails}
            onCategoryNav={(id) => goTo(() => setActiveCategory(id))}
          />
        )}

        <div className={isHome ? 'relative z-10 pt-8' : ''}>{body}</div>
      </div>

      {detailsDeck && (
        <DetailsModal
          deck={detailsDeck}
          onClose={() => setDetailsDeck(null)}
          onPlay={handlePlay}
          onRemove={canEdit ? handleRemove : undefined}
          onRename={canEdit ? renameDeckLink : undefined}
          onSetWinning={canEdit ? setWinning : undefined}
          onNotify={setToast}
          isFavorite={favSet.has(detailsDeck.id)}
          onToggleFavorite={() => toggleFavorite(detailsDeck)}
          onSearch={(q) => {
            setActiveCategory('home')
            setQuery(q)
          }}
          onCategoryNav={(id) => goTo(() => {
            setQuery('')
            setActiveCategory(id)
          })}
        />
      )}

      <ConfirmDialog
        open={!!pendingRemoval}
        title="Remove This Deck?"
        message={
          pendingRemoval
            ? `"${pendingRemoval.title}" will be taken out of the catalog. This cannot be undone.`
            : ''
        }
        confirmLabel="Remove"
        onConfirm={() => removeDeck(pendingRemoval)}
        onClose={() => setPendingRemoval(null)}
      />

      {playing && (
        <DeckPlayer
          deck={playing.deck}
          startIndex={playing.startIndex}
          onClose={() => setPlaying(null)}
        />
      )}

      {addOpen && <AddDeckModal onClose={() => setAddOpen(false)} onAdd={handleAdd} />}

      {searchModalOpen && (
        <SearchModal
          onClose={() => setSearchModalOpen(false)}
          query={query}
          onQueryChange={setQuery}
          industries={industries}
          activeIndustry={activeIndustry}
          onIndustryClick={setActiveIndustry}
          allDecks={decks}
          totalDecks={stats?.total ?? decks.length}
          tagCounts={stats?.byTag}
          onPickDeck={(deck) => {
            setSearchModalOpen(false)
            setDetailsDeck(deck)
          }}
        />
      )}

      <MobileNav
        activeCategory={activeCategory}
        searching={isSearching}
        onSearchClick={() => setSearchModalOpen(true)}
        onCategoryChange={(id) => goTo(() => {
          setActiveCategory(id)
          setQuery('')
          setActiveIndustry(null)
        })}
      />

      {tourOpen && (
        <DemoWizard
          onClose={closeTour}
          onStartDemo={() => {
            closeTour()
            setDemoOpen(true)
          }}
        />
      )}

      {/* Self-driving "how to use" tour — clicks through the app itself. */}
      {demoOpen && <AutoDemo onExit={() => setDemoOpen(false)} />}

      {editingDeck && (
        <EditDeckModal
          deck={editingDeck}
          saving={editSaving}
          error={editError}
          onSave={handleSaveDeck}
          onClose={() => setEditingDeck(null)}
        />
      )}
      <OfflineBanner online={online} />
      <Toast toast={toast} onDismiss={() => setToast(null)} />
    </div>
    </FavoritesProvider>
  )
}

function LoadingScreen() {
  // A spinner that never changes reads as "frozen" after a few seconds. Saying
  // it's slow — and that we're still trying — is the difference between waiting
  // and giving up.
  const [slow, setSlow] = useState(false)
  useEffect(() => {
    const t = setTimeout(() => setSlow(true), 5000)
    return () => clearTimeout(t)
  }, [])

  return (
    <div className="min-h-screen flex flex-col items-center justify-center gap-4 text-white px-6 text-center">
      <Wordmark className="h-10 animate-glow-pulse" />
      <span className="w-6 h-6 border-2 border-white/30 border-t-white rounded-full animate-spin" />
      <span className="text-deck-muted text-sm">Loading the catalog…</span>
      {slow && (
        <span className="text-white/40 text-xs max-w-xs leading-relaxed animate-fade-in">
          This is taking longer than usual — still trying. A slow connection can do this.
        </span>
      )}
    </div>
  )
}

function ErrorScreen({ error, onRetry, onSignOut }) {
  const { title, message } = humanizeError(error, { action: 'load your catalog' })
  const expired = isSessionExpired(error)
  const [retrying, setRetrying] = useState(false)

  const retry = async () => {
    setRetrying(true)
    try {
      await onRetry()
    } finally {
      setRetrying(false)
    }
  }

  return (
    <div className="min-h-screen flex flex-col items-center justify-center gap-4 text-center px-6">
      <Wordmark className="h-8" />
      <h1 className="text-2xl font-black tracking-tight">{title}</h1>
      <p className="text-deck-muted max-w-md text-sm leading-relaxed">{message}</p>

      <div className="flex items-center gap-2 mt-2">
        {expired ? (
          <button
            onClick={onSignOut}
            className="px-5 py-2.5 rounded-lg bg-deck-accent hover:bg-deck-accentDim font-bold text-sm transition-colors"
          >
            Sign in again
          </button>
        ) : (
          <button
            onClick={retry}
            disabled={retrying}
            className="px-5 py-2.5 rounded-lg bg-deck-accent hover:bg-deck-accentDim font-bold text-sm disabled:opacity-60 transition-colors"
          >
            {retrying ? 'Trying…' : 'Try again'}
          </button>
        )}
      </div>

      {/* Only developers can act on this, so only they see it. */}
      {import.meta.env.DEV && error?.code === 'network' && (
        <p className="text-xs text-white/35 mt-3">
          Dev hint: start the Go API with <code className="text-white/60">make run</code> in{' '}
          <code className="text-white/60">backend/</code>.
        </p>
      )}
    </div>
  )
}

function HomeRows({
  continueWatching,
  myList,
  byCategory,
  mostViewed,
  onPlay,
  onDetails,
  onRemove,
  onAddClick,
  onCategoryNav,
}) {
  const { categories } = useTaxonomy()
  // The six the rows above cover by hand.
  const curated = ['company-profile', 'iconic', 'design', 'engineering', 'strategy', 'keynotes']
  const extraCategories = categories.filter(
    (c) => !curated.includes(c.id) && (byCategory[c.id]?.length ?? 0) > 0,
  )

  return (
    <>
      {/* Title and subtitle from Master Data, like every other shelf. The
          subtitle used to be a constant here naming four decks this catalog
          does not hold. */}
      <Row
        title={categories.find((c) => c.id === 'company-profile')?.title || 'Company Profiles'}
        subtitle={categories.find((c) => c.id === 'company-profile')?.description || undefined}
        decks={byCategory['company-profile']}
        onPlay={onPlay}
        onDetails={onDetails}
        onTitleClick={() => onCategoryNav('company-profile')}
        onCategoryClick={onCategoryNav}
      />

      {mostViewed && mostViewed.length > 0 && (
        <TopTenRow
          title="Most Viewed This Week"
          subtitle="What everyone’s been reading."
          decks={mostViewed}
          onPlay={onPlay}
          onDetails={onDetails}
          onCategoryClick={onCategoryNav}
        />
      )}

      {continueWatching.length > 0 && (
        <Row
          title="Continue watching"
          subtitle="Pick up where you left off"
          decks={continueWatching}
          onPlay={onPlay}
          onDetails={onDetails}
        />
      )}

      <TopTenRow
        title="Top Pitch Decks This Week"
        subtitle="The originals that defined startup fundraising."
        decks={byCategory.iconic}
        onPlay={onPlay}
        onDetails={onDetails}
        onTitleClick={() => onCategoryNav('iconic')}
        onCategoryClick={onCategoryNav}
      />

      {myList.length > 0 && (
        <Row
          title="My List"
          subtitle="Decks you've saved"
          decks={myList}
          onPlay={onPlay}
          onDetails={onDetails}
          onRemove={onRemove}
          onTitleClick={() => onCategoryNav('mine')}
        />
      )}

      <Row
        title="Design & Brand"
        subtitle="Methodology, systems, visual thinking."
        decks={byCategory.design}
        onPlay={onPlay}
        onDetails={onDetails}
        onTitleClick={() => onCategoryNav('design')}
        onCategoryClick={onCategoryNav}
      />
      <Row
        title="Engineering & AI"
        subtitle="From the Transformer paper to the 12-factor app."
        decks={byCategory.engineering}
        onPlay={onPlay}
        onDetails={onDetails}
        onTitleClick={() => onCategoryNav('engineering')}
        onCategoryClick={onCategoryNav}
      />
      <Row
        title="Startup Strategy"
        subtitle="How to build, scale, and defend."
        decks={byCategory.strategy}
        onPlay={onPlay}
        onDetails={onDetails}
        onTitleClick={() => onCategoryNav('strategy')}
        onCategoryClick={onCategoryNav}
      />
      <Row
        title="Talks & Keynotes"
        subtitle="Inspiration and frameworks from the masters."
        decks={byCategory.keynotes}
        onPlay={onPlay}
        onDetails={onDetails}
        onTitleClick={() => onCategoryNav('keynotes')}
        onCategoryClick={onCategoryNav}
      />

      {/* Anything added in Master Data since. The rows above are editorial —
          hand-written subtitles, interleaved with Most Viewed and Continue
          watching, one of them a Top Ten — so they are not generated from the
          list. But a category with no row of its own was invisible on the home
          page entirely, which made adding one feel like nothing happened. An
          empty one still gets no row: a title over a blank strip is worse than
          no title. */}
      {extraCategories.map((c) => (
        <Row
          key={c.id}
          title={c.title}
          decks={byCategory[c.id]}
          onPlay={onPlay}
          onDetails={onDetails}
          onTitleClick={() => onCategoryNav(c.id)}
          onCategoryClick={onCategoryNav}
        />
      ))}

      <Footer onAddClick={onAddClick} />
    </>
  )
}

function SearchResults({
  decks,
  total,
  loading = false,
  onLoadMore,
  onPlay,
  onDetails,
  query,
  industryLabel,
  onClearIndustry,
  onClearQuery,
}) {
  // Industry is owned by the page (chip above), so it's hidden here.
  const { filtered, controls } = useDeckFilters(decks)

  return (
    <div className="px-8 md:px-12 pt-32 lg:pt-28">
      <div className="mb-6">
        <div className="text-xs uppercase tracking-widest text-deck-muted">
          {industryLabel && !query ? 'Industry filter' : 'Results for'}
        </div>
        <h2 className="text-3xl font-black mt-1">
          {query ? `"${query}"` : industryLabel}
        </h2>
        <div className="text-sm text-deck-muted mt-1 flex items-center gap-2 flex-wrap">
          <span>{decks.length} matches</span>
          {industryLabel && (
            <>
              <span>·</span>
              <button
                onClick={onClearIndustry}
                className="px-2 py-0.5 rounded-full bg-white/10 hover:bg-white/20 text-white text-xs"
              >
                Industry: {industryLabel} ×
              </button>
            </>
          )}
          {query && industryLabel && (
            <button
              onClick={onClearQuery}
              className="px-2 py-0.5 rounded-full bg-white/10 hover:bg-white/20 text-white text-xs"
            >
              Query: "{query}" ×
            </button>
          )}
        </div>
      </div>
      {decks.length === 0 ? (
        <div className="py-20 text-center text-deck-muted">
          No decks match that. Try another query, or add your own deck.
        </div>
      ) : (
        <>
        <DeckFilters {...controls} hide={['industry']} />
        <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-5">
          {filtered.map((deck) => (
            <div
              key={deck.id}
              className="cursor-pointer"
              onClick={() => onDetails(deck)}
            >
              <div className="aspect-deck rounded-md overflow-hidden ring-1 ring-deck-border card-tilt">
                <Cover deck={deck} sizeClass="text-sm" minimal />
              </div>
              <div className="mt-2 px-0.5">
                <div className="text-sm font-bold leading-snug line-clamp-2">{deck.title}</div>
                <div className="text-xs text-deck-muted mt-0.5 truncate">{deck.author} · {deck.year}</div>
              </div>
            </div>
          ))}
        </div>
        <LoadMore loaded={decks.length} total={total} loading={loading} onLoadMore={onLoadMore} />
        </>
      )}
    </div>
  )
}

function Footer({ onAddClick }) {
  return (
    <div className="px-8 md:px-12 mt-10 text-sm text-deck-muted space-y-3">
      <div className="flex items-center gap-3">
        <Wordmark className="h-5" />
        <span>— Open decks, beautifully presented.</span>
      </div>
      <p className="max-w-2xl leading-relaxed">
        Browse a curated catalog of legendary public presentation decks, or contribute your own
        by uploading PDFs and linking to hosted presentations.{' '}
        <button onClick={onAddClick} className="text-white underline hover:text-deck-accent">
          Add Content →
        </button>
      </p>
    </div>
  )
}
