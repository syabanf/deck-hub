// "Winning Product": the shelf an editor picks by hand at the top of the
// Product page.
//
// Kept as a tag rather than a column of its own. Tags are already stored,
// searched and editable, so marking a deck needs no migration — and anyone who
// types the tag by hand gets the same result as pressing the button.
export const WINNING_CATEGORY = 'product'
export const WINNING_TAG = 'winning product'

const isWinningTag = (tag) => String(tag).trim().toLowerCase() === WINNING_TAG

export const isWinning = (tags) => (tags || []).some(isWinningTag)

export const withWinning = (tags, on) => {
  const rest = (tags || []).filter((t) => !isWinningTag(t))
  return on ? [...rest, WINNING_TAG] : rest
}
