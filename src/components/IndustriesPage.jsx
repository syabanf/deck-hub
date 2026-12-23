import { useMemo, useState } from 'react'
import { useTaxonomy } from '../lib/taxonomy.jsx'
import { IndustryIcon } from '../lib/industryIcons.jsx'

// One photo per industry, chosen by eye to show what the name says. These were
// random picsum images before, so Healthcare could just as well show a beach.
//
// Keyed by slug and served by Unsplash, whose licence allows this use. An
// industry added in Master Data has no photo until one is listed here; it gets
// its own gradient and icon, which beats a picture of something unrelated.
const PHOTOS = {
  tech: '1518770660439-4636190af475', // circuit board
  finance: '1611974789855-9c2a0a7236a3', // trading chart
  healthcare: '1576091160399-112ba8d25d1d', // doctor
  retail: '1441986300917-64674bd600d8', // clothing store
  media: '1598488035139-bdbb2231ce04', // recording studio
  mobility: '1436491865332-7a61a109cc05', // aircraft wing
  education: '1541339907198-e08756dedf3f', // graduates
  enterprise: '1460925895917-afdab827c52f', // dashboard on a laptop
  fnb: '1504674900247-0877df9cc836', // plated food
  manufacturing: '1581091226825-a6a2a5aee158', // engineer at a machine
  energy: '1509391366360-2e959784a276', // solar panels
  agriculture: '1625246333195-78d9c38ad449', // crop rows
  logistics: '1494412574643-ff11b0a5c1c3', // container port
  realestate: '1541888946425-d81bb19240f5', // construction site
  telecom: '1544197150-b99a580bb7a8', // network cabling
  public: '1529107386315-e1a2ed48a620', // parliament chamber
  creative: '1561070791-2526d30994b5', // colour swatches
  property: '1560518883-ce09059eeffa', // model house and keys
}

const industryImage = (id) =>
  PHOTOS[id] && `https://images.unsplash.com/photo-${PHOTOS[id]}?w=600&h=400&fit=crop&q=70&auto=format`

function IndustryTile({ ind, count, onPick }) {
  const [failed, setFailed] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const hasDecks = count > 0
  const photo = industryImage(ind.id)

  return (
    <button
      onClick={() => onPick(ind.id)}
      data-tour="industry-tile"
      className="group relative aspect-[5/3] rounded-xl overflow-hidden ring-1 ring-deck-border shadow-lg card-tilt text-left"
      style={{
        backgroundImage: `linear-gradient(135deg, ${ind.accent} 0%, ${ind.secondary || ind.accent} 100%)`,
      }}
    >
      {photo && !failed && (
        <img
          src={photo}
          alt=""
          loading="lazy"
          onLoad={() => setLoaded(true)}
          onError={() => setFailed(true)}
          className={`absolute inset-0 w-full h-full object-cover img-fade ${
            loaded ? 'is-loaded' : ''
          } group-hover:scale-105 transition-transform duration-500`}
        />
      )}

      {/* Brand-colour wash: enough to tell sectors apart, light enough that the
          photo still reads as what it is. */}
      <div
        className="absolute inset-0 mix-blend-multiply opacity-45"
        style={{
          backgroundImage: `linear-gradient(135deg, ${ind.accent} 0%, ${ind.secondary || ind.accent} 100%)`,
        }}
      />

      {/* Large thematic icon watermark — the per-industry motif */}
      <IndustryIcon
        id={ind.id}
        className="absolute -right-3 -bottom-3 w-24 h-24 md:w-28 md:h-28 text-white/15 group-hover:text-white/25 group-hover:scale-110 transition-all duration-300 pointer-events-none"
      />

      {/* Dark bottom gradient for legibility */}
      <div className="absolute inset-x-0 bottom-0 h-2/3 bg-gradient-to-t from-black/75 via-black/30 to-transparent" />

      {/* Crisp icon chip, top-right (replaces the old emoji) */}
      <span className="absolute top-3 right-3 flex items-center justify-center w-9 h-9 rounded-lg bg-black/30 backdrop-blur ring-1 ring-white/20 text-white group-hover:scale-110 transition-transform">
        <IndustryIcon id={ind.id} size={20} />
      </span>

      {/* Title + count */}
      <div className="absolute inset-x-0 bottom-0 p-3 md:p-4 z-10">
        <div className="font-black text-white drop-shadow-lg leading-tight text-sm md:text-base">
          {ind.title}
        </div>
        <div className="mt-1">
          <span
            className={`text-[10px] uppercase tracking-widest font-bold px-1.5 py-0.5 rounded ${
              hasDecks ? 'bg-white/30 text-white' : 'bg-white/10 text-white/60'
            }`}
          >
            {hasDecks ? `${count} ${count === 1 ? 'deck' : 'decks'}` : 'coming soon'}
          </span>
        </div>
      </div>

      {/* Hover shine */}
      <div className="absolute inset-0 bg-white/0 group-hover:bg-white/10 transition-colors pointer-events-none" />
    </button>
  )
}

// Counts come from GET /decks/stats. They used to be tallied from an in-memory
// copy of the whole catalog, which is exactly the fetch this change removed.
export default function IndustriesPage({ onPickIndustry, counts: rawCounts }) {
  const { industries } = useTaxonomy()
  const counts = useMemo(() => {
    const map = Object.fromEntries(industries.map((i) => [i.id, 0]))
    for (const [id, n] of Object.entries(rawCounts || {})) {
      if (map[id] !== undefined) map[id] = n
    }
    return map
  }, [rawCounts])

  const total = useMemo(() => Object.values(counts).reduce((a, b) => a + b, 0), [counts])

  return (
    <div className="px-6 md:px-12 pt-32 lg:pt-28 pb-16 min-h-screen">
      {/* Header */}
      <div className="mb-8">
        <div className="text-xs uppercase tracking-[0.3em] font-bold text-deck-muted mb-2">
          Browse
        </div>
        <h1 className="text-4xl md:text-5xl font-black tracking-tight">Industries</h1>
        <p className="text-deck-muted mt-1 max-w-2xl">
          Sector-specific decks — from F&amp;B and manufacturing to energy, logistics, and beyond.
          Pick an industry to filter the catalog.
        </p>
        <div className="text-sm text-white/60 mt-3">
          {industries.length} industries · {total} sector-tagged decks
        </div>
      </div>

      {/* Tile grid */}
      <div className="grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 gap-3 md:gap-4">
        {industries.map((ind) => (
          <IndustryTile
            key={ind.id}
            ind={ind}
            count={counts[ind.id] || 0}
            onPick={onPickIndustry}
          />
        ))}
      </div>

      {/* Helper */}
      <div className="mt-10 text-center text-xs text-deck-muted">
        Don&apos;t see your industry?{' '}
        <span className="text-white/70">
          Add content — pick an industry in the form, or it joins your library by default.
        </span>
      </div>
    </div>
  )
}
