import { useState, useRef, useEffect } from 'react'
import SlideBackground from './SlideBackground.jsx'

const CATEGORY_LABEL = {
  'company-profile': 'Company',
  iconic: 'Pitch Deck',
  design: 'Design',
  engineering: 'Engineering',
  strategy: 'Strategy',
  keynotes: 'Keynote',
}

const imageSrc = (deck, w = 800, h = 500) => {
  if (deck.image) return deck.image
  const seed = deck.imageSeed || deck.id || deck.title
  return `https://picsum.photos/seed/${encodeURIComponent(seed)}/${w}/${h}`
}

// Netflix-style poster: photographic thumbnail with gradient overlay + title + badge.
//
// No backdrop-blur on any of this chrome, deliberately. Each blurred element
// makes the browser sample and blur what is behind it on every frame it moves,
// and there is one of these per badge per card: the home page carried 205 of
// them against Settings' 2, which is the whole of the difference in how the
// two pages scroll. The badges sit on bg-black/50 over dark artwork, so the
// blur was buying almost nothing to look at.
// Falls back to the gradient pattern if the image fails to load.
// `minimal`: hides the bottom title block so the caller can render its own (used in grid views).
export default function Cover({
  deck,
  sizeClass = 'text-xs',
  large = false,
  minimal = false,
  // `hideBadges`: drop the corner badges too, for callers that already show the
  // category/year themselves (the details modal) or whose own chrome would
  // collide with them.
  hideBadges = false,
  onCategoryClick,
}) {
  const [imgFailed, setImgFailed] = useState(false)
  const [loaded, setLoaded] = useState(false)
  const imgRef = useRef(null)

  // A cached image can finish decoding before onLoad is wired up, which would
  // otherwise leave it stuck at opacity 0.
  useEffect(() => {
    if (imgRef.current?.complete) setLoaded(true)
  }, [])
  const categoryLabel = CATEGORY_LABEL[deck.category] || ''
  const isLinked = deck.source?.type === 'url'
  const isPdf = deck.source?.type === 'pdf'
  const isVideo = deck.source?.type === 'video'
  const slideCount = deck.slides?.length || deck.slidesCount

  const bottomBlock = !minimal ? (
    <div className="cover-caption absolute inset-x-0 bottom-0 p-3 z-10 max-h-[70%] flex flex-col justify-end overflow-hidden">
      {/* shrink-0 is what keeps a long title readable.
          Flex children shrink by default, so a two-line title inside a capped
          column was squeezed to less than two lines tall — and because the
          clamp below also sets overflow:hidden, the second line was sliced
          through the middle and the subtitle sat on top of the remains. The
          clamp is what bounds the title; the flexbox should not get a second
          opinion about it. */}
      <div
        className="font-black leading-[1.1] tracking-tight text-white drop-shadow-lg overflow-hidden shrink-0"
        style={{
          fontSize: '1.2em',
          display: '-webkit-box',
          WebkitLineClamp: 2,
          WebkitBoxOrient: 'vertical',
        }}
      >
        {deck.title}
      </div>
      {deck.subtitle && (
        <div className="text-white/80 mt-0.5 truncate shrink-0" style={{ fontSize: '0.78em' }}>
          {deck.subtitle}
        </div>
      )}
      <div className="flex items-center gap-1.5 mt-1.5 text-white/70 shrink-0" style={{ fontSize: '0.68em' }}>
        <span className="truncate flex-1">{deck.author}</span>
        {slideCount ? (
          <>
            <span>·</span>
            <span className="font-semibold whitespace-nowrap">{slideCount} slides</span>
          </>
        ) : null}
        {(isLinked || isPdf || isVideo) && (
          <>
            <span>·</span>
            <span
              className={
                isVideo ? 'text-rose-300' : isLinked ? 'text-emerald-300' : 'text-blue-300'
              }
            >
              {isVideo ? 'Video' : isLinked ? 'Linked' : 'PDF'}
            </span>
          </>
        )}
</div>
    </div>
  ) : null

  return (
    <div className={`relative w-full h-full overflow-hidden bg-deck-card ${sizeClass}`}>
      {!imgFailed && (
        <img
          src={imageSrc(deck, large ? 1600 : 800, large ? 900 : 500)}
          alt=""
          ref={imgRef}
          onError={() => setImgFailed(true)}
          onLoad={() => setLoaded(true)}
          loading="lazy"
          className={`poster-zoom img-fade absolute inset-0 w-full h-full object-cover ${
            loaded ? 'is-loaded' : ''
          }`}
        />
      )}
      {imgFailed && (
        <div className="poster-zoom absolute inset-0">
          <SlideBackground gradient={deck.gradient} pattern={deck.pattern} />
        </div>
      )}

      {/* Color wash so text is legible no matter the photo */}
      <div
        className="absolute inset-0"
        style={{
          background: `linear-gradient(160deg, ${deck.gradient?.from || '#222'}55 0%, transparent 45%, rgba(0,0,0,0.85) 100%)`,
        }}
      />
      <div className="absolute inset-x-0 bottom-0 h-2/3 bg-gradient-to-t from-black via-black/70 to-transparent" />

      {/* Top badges */}
      <div
        className={`cover-badges absolute top-0 inset-x-0 p-3 flex items-start justify-between ${
          hideBadges ? 'hidden' : ''
        }`}
      >
        <div className="flex items-center gap-1.5">
          {deck.featured && (
            <span className="text-[10px] uppercase tracking-widest font-black text-deck-accent bg-black/50 px-1.5 py-0.5 rounded">
              Featured
            </span>
          )}
          {categoryLabel && (
            onCategoryClick && deck.category !== 'mine' ? (
              <button
                onClick={(e) => {
                  e.stopPropagation()
                  onCategoryClick(deck.category)
                }}
                className="text-[10px] uppercase tracking-widest font-semibold text-white/90 bg-black/50 hover:bg-black/80 px-1.5 py-0.5 rounded transition-colors"
                title={`More in ${categoryLabel}`}
              >
                {categoryLabel}
              </button>
            ) : (
              <span className="text-[10px] uppercase tracking-widest font-semibold text-white/90 bg-black/50 px-1.5 py-0.5 rounded">
                {categoryLabel}
              </span>
            )
          )}
        </div>
        <span className="text-[10px] font-semibold text-white/90 bg-black/50 rounded px-1.5 py-0.5">
          {deck.year}
        </span>
      </div>

      {bottomBlock}
    </div>
  )
}
