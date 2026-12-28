import test from 'node:test'
import assert from 'node:assert/strict'
import { isWinning, withWinning, WINNING_TAG } from './winning.js'

test('a hand-typed tag counts, whatever its case or spacing', () => {
  assert.equal(isWinning(['erp', ' Winning Product ']), true)
  assert.equal(isWinning(['winning']), false)
  assert.equal(isWinning(undefined), false)
})

test('marking and unmarking leaves the other tags alone', () => {
  assert.deepEqual(withWinning(['erp'], true), ['erp', WINNING_TAG])
  assert.deepEqual(withWinning(['Winning Product', 'erp'], true), ['erp', WINNING_TAG])
  assert.deepEqual(withWinning(['erp', 'WINNING PRODUCT'], false), ['erp'])
})
