import { useRef, useState, useEffect } from 'react'
import Card from './Card.jsx'
import { smoothScrollBy, attachScrollCancel } from '../lib/scroll.js'
import { ChevronLeft, ChevronRight } from '../lib/icons.jsx'

// Netflix-signature row: giant outlined numerals beside each cover.
//
// `gutter` is the side padding, which has to match the page the row sits on.
export default function TopTenRow({
  title,
  subtitle,
  decks,
  onPlay,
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
  const badge = (
    <span className="text-xs uppercase tracking-widest font-bold text-deck-accent whitespace-nowrap">
      Top 10
    </span>
  )

  return (
    <section className="mb-8 group/row">
      <div className={`${gutter} mb-2 flex items-baseline gap-3`}>
        {onTitleClick ? (
          <button
            onClick={onTitleClick}
            className="group/title inline-flex items-baseline gap-3 text-left hover:text-white"
          >
            <h2 className="text-xl md:text-2xl font-bold tracking-tight">{title}</h2>
            {/* Before the hover hint, which holds its space while invisible. */}
            {badge}
            <span className="hidden sm:inline text-sm text-deck-accent font-bold opacity-0 -translate-x-1 group-hover/title:opacity-100 group-hover/title:translate-x-0 transition-[opacity,transform] duration-200 ease-out">
              Explore all ›
            </span>
          </button>
        ) : (
          <h2 className="text-xl md:text-2xl font-bold tracking-tight">{title}</h2>
        )}
        {!onTitleClick && badge}
      </div>
      {subtitle && (
        <p className={`${gutter} text-sm text-deck-muted mb-2 -mt-1`}>{subtitle}</p>
      )}

      <div className="relative">
        <div
          ref={scrollerRef}
          className={`flex gap-4 md:gap-6 ${gutter} pt-6 pb-10 overflow-x-auto no-scrollbar scroll-snap-x`}
        >
          {top.map((deck, i) => (
            <div key={deck.id} className="group/ten relative flex items-end flex-shrink-0">
              {/* Rank numeral, outlined and as tall as the card. The box is
                  narrower than the digit, so every card starts the same
                  distance from its neighbour and covers the digit's right
                  edge. Two digits get a wider box. */}
              <div
                aria-hidden="true"
                onClick={() => onDetails(deck)}
                className={`shrink-0 mb-[3px] md:mb-[4px] select-none cursor-pointer whitespace-nowrap font-black leading-[0.73] tracking-[-0.06em] text-deck-bg transition-transform duration-300 ease-out group-hover/ten:-translate-x-1 text-[148px] sm:text-[190px] md:text-[242px] ${
                  i < 9 ? 'w-[62px] sm:w-[80px] md:w-[104px]' : 'w-[132px] sm:w-[170px] md:w-[218px]'
                }`}
                style={{
                  // Stroke first, fill on top: the font builds some digits from
                  // overlapping outlines, and drawn the other way round the
                  // overlap shows as a stray star inside the 2. The fill hides
                  // the inner half, hence twice the width.
                  WebkitTextStroke: '5px #50505a',
                  paintOrder: 'stroke fill',
                }}
              >
                {i + 1}
              </div>
              {/* The same card as every other row, so the sizes always match. */}
              <div className="relative z-10 hover:z-20">
                <Card deck={deck} onPlay={onPlay} onDetails={onDetails} onCategoryClick={onCategoryClick} />
              </div>
            </div>
          ))}
        </div>

        {canPrev && (
          <button
            onClick={() => scrollBy(-1)}
            className="hidden md:flex absolute left-0 top-6 bottom-10 w-14 items-center justify-start pl-2 row-arrow-fade-left opacity-0 group-hover/row:opacity-100 transition-opacity z-20"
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
            className="hidden md:flex absolute right-0 top-6 bottom-10 w-14 items-center justify-end pr-2 row-arrow-fade opacity-0 group-hover/row:opacity-100 transition-opacity z-20"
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
