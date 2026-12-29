import test from 'node:test'
import assert from 'node:assert/strict'

import { groupByIndustry } from './grouping.js'

const industries = [
  { id: 'fnb', title: 'Food & Beverage' },
  { id: 'retail', title: 'Retail' },
  { id: 'tech', title: 'Technology' },
]
const deck = (id, industry) => ({ id, industry })
const shape = (groups) => groups.map((g) => [g.title, g.decks.map((d) => d.id)])

test('largest group first, ties by title, deck order kept', () => {
  const decks = [deck(1, 'tech'), deck(2, 'retail'), deck(3, 'fnb'), deck(4, 'retail')]
  assert.deepEqual(shape(groupByIndustry(decks, industries)), [
    ['Retail', [2, 4]],
    ['Food & Beverage', [3]],
    ['Technology', [1]],
  ])
})

test('empty and retired industries share one Other group at the end', () => {
  const decks = [deck(1, ''), deck(2, 'gone'), deck(3, undefined), deck(4, 'fnb')]
  assert.deepEqual(shape(groupByIndustry(decks, industries)), [
    ['Food & Beverage', [4]],
    ['Other', [1, 2, 3]],
  ])
})

test('no decks, no groups', () => {
  assert.deepEqual(groupByIndustry([], industries), [])
})
