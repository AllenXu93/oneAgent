import test from 'node:test'
import assert from 'node:assert/strict'
import { probe, usage } from '../integration/prefix.js'

test('Pi HTTP wire prefix and cache metrics preserve missing vs explicit zero', async () => {
  const rows = await probe()
  assert.equal(rows.length, 5)
  assert.ok(
    rows.every(
      (row) =>
        row.sameTools &&
        row.sameSystem &&
        row.cacheRead === null &&
        row.input === null &&
        row.firstTokenMs >= 0,
    ),
  )
  assert.equal(rows[0].wirePrefixBytes, rows[1].wirePrefixBytes)
  assert.deepEqual(
    rows.map((row) => row.inherited),
    [true, true, true, true, false],
  )
  assert.ok(rows[2].wirePrefixBytes > rows[4].wirePrefixBytes + 4000)
  assert.equal(rows[2].messagePrefixBytes, rows[3].messagePrefixBytes)
  assert.deepEqual(usage({ prompt_tokens: 123, prompt_tokens_details: { cached_tokens: 0 } }), {
    input: 123,
    cacheRead: 0,
    cacheWrite: null,
    cost: null,
  })
})
