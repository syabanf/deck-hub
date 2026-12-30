// Uploaded files open only through the signed link the server sends beside the
// stored path. Two mistakes are easy here and neither shows in review: playing
// the bare path (a 403), and writing the signed one back to the deck (works for
// two days, then the deck is broken for good).
//
// Run: node --test src/lib/filelinks.test.mjs
import { test, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { api, normalizeDeck } from './api.js'
import { downloadUrl, downloadable } from './share.js'

const SIG = '?exp=1&sig=abc'
const upload = (type, ext) => ({
  id: 'd1', title: 'Profil WIT', coverImage: '/uploads/c.jpg', coverUrl: `/uploads/c.jpg${SIG}`,
  source: { type, value: `/uploads/f.${ext}`, fileUrl: `/uploads/f.${ext}${SIG}` },
})

test('an uploaded file plays from the signed link and keeps the stored path', () => {
  for (const [type, ext] of [['pdf', 'pdf'], ['video', 'mp4'], ['photos', 'jpg']]) {
    const deck = normalizeDeck(upload(type, ext))
    assert.ok(deck.source.value.endsWith(`/uploads/f.${ext}${SIG}`), type)
    assert.equal(deck.source.raw, `/uploads/f.${ext}`)
    assert.equal(deck.coverImage, '/uploads/c.jpg')
    assert.ok(deck.image.endsWith(`/uploads/c.jpg${SIG}`))
  }
  assert.equal(normalizeDeck(upload('video', 'mp4')).source.kind, 'native')
})

test('gallery photos use their signed links', () => {
  const deck = normalizeDeck({
    ...upload('photos', 'jpg'), images: [{ url: '/uploads/f.jpg', name: 'a.jpg', fileUrl: `/uploads/f.jpg${SIG}` }],
  })
  assert.ok(deck.images[0].url.endsWith(SIG))
})

test('a link to somebody else’s page is left as it was', () => {
  const deck = normalizeDeck({ id: 'd2', source: { type: 'url', value: 'https://example.com/x' } })
  assert.equal(deck.source.value, 'https://example.com/x')
  assert.equal(downloadable(deck), false)
})

test('a download keeps the signature and adds a readable name', () => {
  const url = new URL(downloadUrl(normalizeDeck(upload('pdf', 'pdf'))), 'http://x')
  assert.equal(url.searchParams.get('sig'), 'abc')
  assert.equal(url.searchParams.get('download'), 'Profil WIT.pdf')
})

let calls
beforeEach(() => {
  calls = []
  globalThis.localStorage = { getItem: () => JSON.stringify({ token: 't' }), setItem() {}, removeItem() {} }
  globalThis.fetch = async (url, init) => {
    calls.push({ url, auth: init.headers.Authorization })
    return new Response('[]', { status: 200 })
  }
})

test('browsing the catalog sends the token; a share link does not need one', async () => {
  await api.listDecks({ category: 'project' })
  await api.listDecksByIds(['a'])
  await api.deckStats()
  assert.deepEqual(calls.map((c) => c.auth), ['Bearer t', 'Bearer t', 'Bearer t'])

  await api.getDeck('a')
  await api.getDeckBySlug('b')
  assert.deepEqual(calls.slice(3).map((c) => c.auth), [undefined, undefined])
  assert.ok(calls[3].url.endsWith('/decks/a'))
})
