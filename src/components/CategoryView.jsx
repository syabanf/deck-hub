import Cover from './Cover.jsx'
import TopTenRow from './TopTenRow.jsx'
import DeckFilters, { useDeckFilters } from './DeckFilters.jsx'
import LoadMore from './LoadMore.jsx'
import { useFavorites } from '../lib/favoritesContext.jsx'
import { groupByIndustry, GROUPED_CATEGORY } from '../lib/grouping.js'
import { isWinning, WINNING_CATEGORY } from '../lib/winning.js'
import { useTaxonomy } from '../lib/taxonomy.jsx'
import { PlayIcon, ChevronDown, TrashIcon, BookmarkIcon, BookmarkFilledIcon, UploadIcon } from '../lib/icons.jsx'

// Accent colours for the shelves that shipped with the app. Styling, not
// content: the titles and the copy under them come from Master Data, so a
// category added there reads correctly instead of landing on a page titled
// "Decks" with somebody else's description under it.
const ACCENTS = {
  'company-profile': '#7f00ff',
  iconic: '#ff5f6d',
  design: '#7f00ff',
  engineering: '#00c6fb',
  strategy: '#f7971e',
  keynotes: '#cb2d3e',
  mine: '#11998e',
  uploads: '#f7971e',
}

// Neither of these is a taxonomy term — they are views of one person's own
// decks — so their headings live here rather than in the master lists.
const PERSONAL = {
  mine: {
    title: 'My List',
    description: 'Decks you have saved. Tap the bookmark on any deck to add it here.',
  },
  uploads: {
    title: 'My Library',
    description: 'Everything you have uploaded with this account.',
  },
}

function GridCard({ deck, onPlay, onDetails, onRemove, onCategoryClick }) {
  const { favSet, toggle } = useFavorites()
  const isFav = favSet.has(deck.id)
  return (
    <div
      className="group relative cursor-pointer"
      onClick={() => onDetails(deck)}
    >
      <div className="aspect-deck relative rounded-md overflow-hidden ring-1 ring-deck-border bg-deck-card shadow-lg card-tilt group-hover:ring-white/20">
        <Cover deck={deck} sizeClass="text-sm" minimal onCategoryClick={onCategoryClick} />

        {/* Action cluster over a scrim. There is no hover on a touch screen, so
            below md the cluster is simply always visible — otherwise play and
            bookmark are unreachable on a phone. */}
        <div className="absolute inset-x-0 bottom-0 p-3 pt-10 flex items-center gap-1.5 bg-gradient-to-t from-black/90 via-black/50 to-transparent opacity-100 md:opacity-0 md:group-hover:opacity-100 transition-opacity">
          <button
            onClick={(e) => {
              e.stopPropagation()
              onPlay(deck)
            }}
            className="flex items-center justify-center w-9 h-9 rounded-full bg-white text-black hover:bg-white/90 hover:scale-110 transition-[transform,background-color] duration-200 ease-out shadow-lg"
            title="Open deck"
          >
            <PlayIcon size={15} />
          </button>
          <button
            onClick={(e) => {
              e.stopPropagation()
              toggle(deck)
            }}
            className={`flex items-center justify-center w-8 h-8 rounded-full border hover:scale-110 transition-[transform,background-color,border-color] duration-200 ease-out ${
              isFav ? 'bg-white/20 border-white text-white' : 'bg-black/40 border-white/40 hover:border-white'
            }`}
            title={isFav ? 'In My List' : 'Add to My List'}
            aria-label={isFav ? 'In My List' : 'Add to My List'}
          >
            {isFav ? <BookmarkFilledIcon size={14} /> : <BookmarkIcon size={14} />}
          </button>
          <button
            onClick={(e) => {
              e.stopPropagation()
              onDetails(deck)
            }}
            className="flex items-center justify-center w-8 h-8 rounded-full bg-black/40 hover:border-white border border-white/40 hover:scale-110 transition-[transform,background-color,border-color] duration-200 ease-out"
            title="More info"
          >
            <ChevronDown size={15} />
          </button>
          {onRemove && (
            <button
              onClick={(e) => {
                e.stopPropagation()
                onRemove(deck)
              }}
              className="ml-auto flex items-center justify-center w-8 h-8 rounded-full bg-black/40 hover:bg-red-600/80 border border-white/40 hover:scale-110 transition-[transform,background-color,border-color] duration-200 ease-out"
              title="Remove"
            >
              <TrashIcon size={14} />
            </button>
          )}
        </div>
      </div>

      {/* Title block under the card */}
      <div className="mt-2 px-0.5">
        <div className="text-sm font-bold leading-snug line-clamp-2">{deck.title}</div>
        {deck.subtitle && (
          <div className="text-xs text-deck-muted mt-0.5 line-clamp-1">{deck.subtitle}</div>
        )}
        <div className="text-xs text-deck-muted mt-1 flex items-center gap-1.5 truncate">
          <span className="truncate">{deck.author}</span>
          {/* Source-based decks have no slide count — don't render "— slides".
              Ternary, not &&: a count of 0 would otherwise print a stray "0". */}
          {deck.slides?.length || deck.slidesCount ? (
            <>
              <span>·</span>
              <span className="whitespace-nowrap">
                {deck.slides?.length || deck.slidesCount} slides
              </span>
            </>
          ) : null}
        </div>
      </div>
    </div>
  )
}

export default function CategoryView({
  categoryId,
  decks,
  total,
  loading = false,
  onLoadMore,
  onPlay,
  onDetails,
  onRemove,
  onAddClick,
  onCategoryClick,
  canEdit = false,
}) {
  const { categories, industries } = useTaxonomy()
  // Title and copy come from Master Data. They used to be constants in this
  // file, which meant a category added by an admin arrived as a page titled
  // "Decks", and the six that shipped carried descriptions naming decks this
  // catalog does not hold.
  const term = categories.find((c) => c.id === categoryId)
  const meta =
    PERSONAL[categoryId]
      ? { ...PERSONAL[categoryId], accent: ACCENTS[categoryId] }
      : {
          title: term?.title || 'Decks',
          description: term?.description || '',
          accent: term?.accent || ACCENTS[categoryId],
        }
  const isEmpty = decks.length === 0
  const { filtered, controls } = useDeckFilters(decks)

  // The Product page leads with the decks an editor picked. They stay in the
  // list below as well: that one is ranked by views, and leaving out the most
  // viewed deck because it is also a winner would make the ranking untrue.
  const sectioned = categoryId === WINNING_CATEGORY
  // Always by views, whatever the list below is sorted by: the row prints a
  // rank beside each deck, and a rank that changed with the sort would mean
  // nothing.
  const winners = sectioned
    ? filtered
        .filter((d) => isWinning(d.tags))
        .sort((a, b) => (b.viewCount || 0) - (a.viewCount || 0))
    : []

  // Project decks are looked up by the client's line of business, so that page
  // is laid out by industry instead of as one long list.
  const groups = categoryId === GROUPED_CATEGORY ? groupByIndustry(filtered, industries) : null

  const card = (deck) => (
    <GridCard
      key={deck.id}
      deck={deck}
      onPlay={onPlay}
      onDetails={onDetails}
      onRemove={onRemove}
      onCategoryClick={onCategoryClick}
    />
  )
  const grid = (list) => (
    <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-5">
      {list.map(card)}
    </div>
  )

  return (
    <div className="px-6 md:px-12 pt-32 lg:pt-28 pb-16 min-h-screen">
      <div className="relative mb-8 pb-6 border-b border-deck-border">
        <div
          className="absolute -top-2 left-0 w-16 h-1 rounded-full"
          style={{ background: meta.accent }}
        />
        <div className="text-xs uppercase tracking-[0.3em] font-bold text-deck-muted mb-2">
          {PERSONAL[categoryId] ? 'Yours' : 'Category'}
        </div>
        <h1 className="text-4xl md:text-5xl font-black tracking-tight">{meta.title}</h1>
        {/* Nothing rendered when there is no description. An empty line of
            copy is better than an invented one. */}
        {meta.description && (
          <p className="text-deck-muted mt-2 max-w-2xl">{meta.description}</p>
        )}
      </div>

      {isEmpty ? (
        // Asking the server is not the same as having nothing: without this the
        // page says "empty" for as long as the request takes.
        loading && categoryId === 'uploads' ? (
          <p className="text-center py-20 text-deck-muted">Loading…</p>
        ) : (
          <EmptyState categoryId={categoryId} canEdit={canEdit} onAddClick={onAddClick} />
        )
      ) : (
        <>
        <DeckFilters {...controls} />
        <div
          key={`${controls.industry}-${controls.year}-${controls.source}-${controls.sort}`}
          className="content-in"
        >
          {/* Readers never see an empty shelf; whoever can fill it is told how. */}
          {winners.length > 0 && (
            // Out to the page edges, so the row scrolls under them as on Home.
            <div className="-mx-6 md:-mx-12">
              <TopTenRow
                title="Winning Product"
                decks={winners}
                onPlay={onPlay}
                onDetails={onDetails}
                onCategoryClick={onCategoryClick}
                gutter="px-6 md:px-12"
              />
            </div>
          )}
          {sectioned && winners.length === 0 && canEdit && !controls.isFiltered && (
            <section className="mb-12">
              <SectionHeading>Winning Product</SectionHeading>
              <p className="text-sm text-deck-muted rounded-lg border border-dashed border-deck-border px-4 py-6">
                Nothing picked yet. Click a deck below, then “Mark as Winning Product”.
              </p>
            </section>
          )}
          {/* The heading follows the sort, so it never claims a ranking the
              list is not in. */}
          {sectioned && filtered.length > 0 && (
            <SectionHeading>
              {controls.sort === 'views' ? 'Most Viewed' : 'All Products'}
            </SectionHeading>
          )}
          {groups ? <GroupedGrid groups={groups} card={card} /> : grid(filtered)}
        </div>
        {/* Client-side filters narrow the loaded page; Load more fetches the
            next one from the server. Both counts are shown so it's clear which
            is which. */}
        <LoadMore
          loaded={decks.length}
          total={total}
          loading={loading}
          onLoadMore={onLoadMore}
        />
        </>
      )}
    </div>
  )
}

// How many columns a group takes at each breakpoint: as many as it has decks,
// up to a full row. Small groups then share a row rather than each leaving
// three empty columns beside one card. Written out because Tailwind only keeps
// class names it can find in the source.
const GROUP_SPAN = {
  1: '',
  2: 'sm:col-span-2',
  3: 'sm:col-span-2 md:col-span-3',
  4: 'sm:col-span-2 md:col-span-3 lg:col-span-4',
}
const GROUP_COLS = {
  1: '',
  2: 'sm:grid-cols-2',
  3: 'sm:grid-cols-2 md:grid-cols-3',
  4: 'sm:grid-cols-2 md:grid-cols-3 lg:grid-cols-4',
}

function GroupedGrid({ groups, card }) {
  return (
    <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-x-5 gap-y-10">
      {groups.map(({ id, title, decks }) => {
        const size = Math.min(decks.length, 4)
        return (
          <section key={id} className={`min-w-0 ${GROUP_SPAN[size]}`}>
            <h2 className="flex items-baseline gap-2 mb-3 pb-2 border-b border-deck-border text-lg font-bold tracking-tight">
              <span className="truncate">{title}</span>
              <span className="text-xs font-bold text-deck-muted tabular-nums">{decks.length}</span>
            </h2>
            <div className={`grid grid-cols-1 gap-5 ${GROUP_COLS[size]}`}>{decks.map(card)}</div>
          </section>
        )
      })}
    </div>
  )
}

function SectionHeading({ children }) {
  return <h2 className="text-xl md:text-2xl font-bold tracking-tight mb-4">{children}</h2>
}

function EmptyState({ categoryId, canEdit, onAddClick }) {
  if (categoryId === 'uploads') {
    return (
      <div className="text-center py-20 max-w-md mx-auto">
        <div className="w-16 h-16 mx-auto mb-4 rounded-full bg-deck-card flex items-center justify-center text-white/50">
          <UploadIcon size={26} />
        </div>
        <h3 className="text-xl font-bold mb-2">Nothing uploaded yet</h3>
        <p className="text-deck-muted text-sm">
          {canEdit
            ? 'What you add with this account collects here. Older decks, added before the catalog recorded who uploaded them, are not listed.'
            : 'Your account can view decks but not add them. An admin can change that.'}
        </p>
        {canEdit && (
          <button
            onClick={onAddClick}
            className="mt-5 px-4 h-10 rounded-lg bg-deck-accent hover:bg-deck-accentDim font-bold text-sm transition-colors"
          >
            Add Content
          </button>
        )}
      </div>
    )
  }
  if (categoryId === 'mine') {
    return (
      <div className="text-center py-20 max-w-md mx-auto">
        <div className="w-16 h-16 mx-auto mb-4 rounded-full bg-deck-card flex items-center justify-center text-white/50">
          <BookmarkIcon size={26} />
        </div>
        <h3 className="text-xl font-bold mb-2">My List is empty</h3>
        <p className="text-deck-muted text-sm">
          Save the decks you'll come back to. Hover any deck and tap the
          bookmark, or open a deck and use “Add to My List”.
        </p>
      </div>
    )
  }
  return (
    <div className="text-center py-20 text-deck-muted">
      No decks here yet.
    </div>
  )
}
