// The Project Deck page is shown in sections, one per industry.
export const GROUPED_CATEGORY = 'project'

const OTHER = 'other'

// Splits decks into industry groups, keeping the order the decks came in
// inside each group so the page's sort still applies there.
//
// Largest group first, ties by title: the order does not move around when the
// sort changes. Decks whose industry is empty or no longer in Master Data go
// under "Other", last, rather than disappearing.
export function groupByIndustry(decks, industries) {
  const titles = new Map(industries.map((i) => [i.id, i.title]))
  const groups = new Map()
  for (const deck of decks) {
    const known = titles.has(deck.industry)
    const key = known ? `industry:${deck.industry}` : OTHER
    if (!groups.has(key)) {
      groups.set(key, { id: key, title: known ? titles.get(deck.industry) : 'Other', decks: [] })
    }
    groups.get(key).decks.push(deck)
  }
  return [...groups.values()].sort(
    (a, b) =>
      (a.id === OTHER) - (b.id === OTHER) ||
      b.decks.length - a.decks.length ||
      a.title.localeCompare(b.title),
  )
}
