import { useRef, useState, useEffect } from 'react'
import Cover from './Cover.jsx'
import { smoothScrollBy, attachScrollCancel } from '../lib/scroll.js'
import { ChevronLeft, ChevronRight } from '../lib/icons.jsx'

// Netflix-signature row: giant outlined numerals beside each cover.
//
// `gutter` is the side padding, which has to match the page the row sits on.
export default function TopTenRow({
  title,
  subtitle,
  decks,
  onDetails,
  onTitleClick,
  onCategoryClick,
  gutter = 'px-8 md:px-12',
}) {
  const scrollerRef = useRef(null)
  const [canPrev, setCanPrev] = useState(false)
  const [canNext, setCanNext] = useState(true)

  const updateScrollState = () => {
    const el = scrollerRef.current
    if (!el) return
    setCanPrev(el.scrollLeft > 4)
    setCanNext(el.scrollLeft + el.clientWidth < el.scrollWidth - 4)
  }

  useEffect(() => {
    updateScrollState()
    const el = scrollerRef.current
    if (!el) return
    el.addEventListener('scroll', updateScrollState, { passive: true })
    const ro = new ResizeObserver(updateScrollState)
    ro.observe(el)
    const detachCancel = attachScrollCancel(el)
    return () => {
      el.removeEventListener('scroll', updateScrollState)
      ro.disconnect()
      detachCancel()
    }
  }, [decks])

  const scrollBy = (dir) => {
    const el = scrollerRef.current
    if (!el) return
    smoothScrollBy(el, dir * el.clientWidth * 0.8)
  }

  if (!decks || decks.length === 0) return null
  const top = decks.slice(0, 10)

  return (
    <section className="mb-12 group/row">
      <div className={`${gutter} mb-3 flex items-baseline gap-3`}>
        {onTitleClick ? (
          <button
            onClick={onTitleClick}
            className="group/title inline-flex items-baseline gap-2 hover:text-white"
          >
            <h2 className="text-xl md:text-2xl font-bold tracking-tight">{title}</h2>
            <span className="text-sm text-deck-accent font-bold opacity-0 -translate-x-1 group-hover/title:opacity-100 group-hover/title:translate-x-0 transition-[opacity,transform] duration-200 ease-out">
              Explore all ›
            </span>
          </button>
        ) : (
          <h2 className="text-xl md:text-2xl font-bold tracking-tight">{title}</h2>
        )}
        <span className="text-xs uppercase tracking-widest font-bold text-deck-accent">
          Top 10
        </span>
      </div>
      {subtitle && (
        <p className={`${gutter} text-sm text-deck-muted mb-3 -mt-2`}>{subtitle}</p>
      )}

      <div className="relative">
        <div
          ref={scrollerRef}
          className={`flex gap-4 ${gutter} pt-4 pb-10 overflow-x-auto no-scrollbar scroll-snap-x`}
        >
          {top.map((deck, i) => (
            <div
              key={deck.id}
              className="group/ten relative flex items-end flex-shrink-0 cursor-pointer card-tilt min-w-[248px] sm:min-w-[320px] md:min-w-[380px]"
              onClick={() => onDetails(deck)}
            >
              {/* Giant rank numeral on the left, outlined. */}
              <div
                className="select-none font-black leading-[0.75] text-deck-bg pointer-events-none transition-transform duration-300 ease-out group-hover/ten:-translate-x-1 text-[150px] sm:text-[200px] md:text-[250px] -mr-8 sm:-mr-11 md:-mr-[54px]"
                style={{
                  // Stroke first, fill on top: the font builds some digits from
                  // overlapping outlines, and drawn the other way round the
                  // overlap shows as a stray star inside the 2. The fill hides
                  // the inner half, hence twice the width.
                  WebkitTextStroke: '6px #55555f',
                  paintOrder: 'stroke fill',
                  zIndex: 0,
                }}
              >
                {i + 1}
              </div>
              {/* shrink-0: "10" is two digits wide and used to squeeze its own
                  cover. On phones the cover is too short for badges and a
                  two-line title, so the badges go and the caption takes the room. */}
              <div className="relative z-10 shrink-0 max-sm:[&_.cover-badges]:hidden max-sm:[&_.cover-caption]:max-h-full aspect-deck w-[150px] sm:w-[190px] md:w-[220px] rounded-md overflow-hidden ring-1 ring-deck-border shadow-2xl transition-shadow duration-300 group-hover/ten:ring-white/30">
                <Cover deck={deck} sizeClass="text-xs" onCategoryClick={onCategoryClick} />
              </div>
            </div>
          ))}
        </div>

        {canPrev && (
          <button
            onClick={() => scrollBy(-1)}
            className="hidden md:flex absolute left-0 top-4 bottom-10 w-14 items-center justify-start pl-2 row-arrow-fade-left opacity-0 group-hover/row:opacity-100 transition-opacity z-20"
            aria-label="Scroll left"
          >
            <span className="flex items-center justify-center w-9 h-9 rounded-full bg-black/60 hover:bg-black/90 hover:scale-110 transition-[transform,background-color] duration-200 ease-out">
              <ChevronLeft size={22} />
            </span>
          </button>
        )}
        {canNext && (
          <button
            onClick={() => scrollBy(1)}
            className="hidden md:flex absolute right-0 top-4 bottom-10 w-14 items-center justify-end pr-2 row-arrow-fade opacity-0 group-hover/row:opacity-100 transition-opacity z-20"
            aria-label="Scroll right"
          >
            <span className="flex items-center justify-center w-9 h-9 rounded-full bg-black/60 hover:bg-black/90 hover:scale-110 transition-[transform,background-color] duration-200 ease-out">
              <ChevronRight size={22} />
            </span>
          </button>
        )}
      </div>
    </section>
  )
}
