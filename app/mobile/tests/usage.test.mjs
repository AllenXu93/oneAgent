import test from 'node:test'
import assert from 'node:assert/strict'
import { usageWindow, summarizeUsage, validUsageRows } from '../src/lib/usage.ts'

const now = new Date(2026, 0, 2, 13, 15)
const row = {
  time: now.toISOString(), engine: 'codex', model: 'a', machine: 'mac', project: 'App',
  input: 10, output: 20, cache_read: 80, cache_write: 10, calls: 2, cost_usd: 1.25, priced: true,
}
const rows = [
  row,
  { ...row, time: new Date(2025, 11, 31, 18).toISOString(), machine: 'linux', long_context: true, cost_usd: 2 },
  { ...row, engine: 'pi', model: 'b', project: '', priced: false, cost_usd: 99 },
]

test('yesterday ends at local midnight, multi-day ranges cross the new year and include today', () => {
  assert.deepEqual(usageWindow(-1, now), { from: new Date(2026, 0, 1), to: new Date(2026, 0, 2), days: 1 })
  assert.deepEqual(usageWindow(7, now), { from: new Date(2025, 11, 27), to: now, days: 7 })
  const { trend } = summarizeUsage([row], usageWindow(1, now), {}, 'model')
  assert.equal(trend.length, 24)
  assert.equal(trend[13].tokens, 120)
  assert.equal(trend[12].calls, 0)
})

test('trend preserves empty dates and splits priced and unpriced calls without marking unknown prices as zero', () => {
  const { trend, hit, total, groups } = summarizeUsage(rows, usageWindow(3, now), {}, 'model')
  assert.deepEqual(trend.map(i => [i.label, i.calls]), [['12/31', 2], ['1/1', 0], ['1/2', 4]])
  assert.equal(hit, 0.8)
  assert.equal(total.longCalls, 2)
  assert.equal(total.tokens, 360)
  assert.equal(total.cost, 3.25)
  assert.ok(total.partial && total.priced)
  assert.equal(groups[0][1].cost, 3.25)
  assert.equal(groups[1][1].priced, false)
  assert.equal(trend.reduce((sum, item) => sum + item.tokens, 0), total.tokens)
})

test('machine, workspace and agent filters intersect, including unassigned calls and zero-dollar rates', () => {
  const range = usageWindow(3, now)
  const only = summarizeUsage(rows, range, { project: 'App', machine: 'linux', engine: 'codex' }, 'model')
  assert.equal(only.total.calls, 2)
  assert.equal(only.total.cost, 2)
  assert.equal(only.total.partial, false)
  assert.equal(summarizeUsage(rows, range, { project: '' }, 'engine').groups[0][0], 'pi')
  const free = summarizeUsage([{ ...row, cost_usd: 0 }], range, {}, 'project')
  assert.ok(free.total.priced && !free.total.partial)
  assert.equal(summarizeUsage([], range, {}, 'machine').hit, undefined)
})

test('session model totals retain known amounts across rate changes without inventing a time chart', () => {
  const model = { model: 'foo', input: 50, output: 20, calls: 4, priced: false, cost_usd: 0.42 }
  const { trend, total } = summarizeUsage([model], undefined, {}, 'model')
  assert.deepEqual(trend, [])
  assert.equal(total.tokens, 70)
  assert.equal(total.cost, 0.42)
  assert.ok(total.partial && total.priced)
})

test('malformed usage fails as a unit and older gateways may omit prices', () => {
  assert.ok(validUsageRows([{ ...row, priced: undefined, cost_usd: undefined }]))
  for (const invalid of [null, { ...row, machine: {} }, { ...row, calls: '2' }, { ...row, time: 'unknown' }, { ...row, cost_usd: -1 }]) {
    assert.equal(validUsageRows([row, invalid]), false)
  }
})
