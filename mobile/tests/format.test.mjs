import assert from 'node:assert/strict'
import test from 'node:test'

import { listStatus, listStatusMatches, statusLabel, statusTone, windowCutoff } from '../src/lib/format.ts'

function at(daysAgo) {
  return new Date(Date.now() - daysAgo * 86_400_000).toISOString()
}

test('activity filters match the desktop states without a default cutoff', () => {
  const now = Date.now()
  assert.equal(windowCutoff('all', now), 0)
  assert.equal(listStatus({ status: 'in_progress', updated_at: at(0) }, now), '运行中')
  assert.equal(listStatus({ status: 'held', updated_at: at(0) }, now), '待处理')
  assert.equal(listStatus({ status: 'incomplete', incomplete_reason: 'input_required', updated_at: at(30) }, now), '待处理')
  assert.equal(listStatus({ status: 'incomplete', incomplete_reason: 'interrupted', updated_at: at(2) }, now), '已结束')
  assert.equal(listStatus({ status: 'failed', updated_at: at(3) }, now), undefined)
})

test('status selections retain answers, completed turns and old failures', () => {
  const now = Date.now()
  const waiting = { status: 'incomplete', incomplete_reason: 'input_required', updated_at: at(30) }
  assert.equal(listStatusMatches(waiting, '待回答', now), true)
  assert.equal(listStatusMatches(waiting, '仅活跃', now), true)
  assert.equal(listStatusMatches({ status: 'done' }, '已完成', now), true)
  assert.equal(listStatusMatches({ status: 'cancelled' }, '已完成', now), false)
  assert.equal(listStatusMatches({ status: 'error', updated_at: at(30) }, '失败', now), true)
})

test('status tone names one colour per outcome', () => {
  assert.equal(statusTone({ status: 'in_progress' }), 'run')
  assert.equal(statusTone({ status: 'held' }), 'wait')
  assert.equal(statusTone({ status: 'failed' }), 'fail')
  assert.equal(statusTone({ status: 'completed' }), 'ok')
  assert.equal(statusTone({ status: 'cancelled' }), 'idle')
})

test('a session waiting for an answer stays amber however old', () => {
  const session = { status: 'incomplete', incomplete_reason: 'input_required', updated_at: at(30) }
  assert.equal(statusTone(session), 'wait')
  assert.equal(statusLabel(session), '等回答')
})

test('an abandoned conversation quiets after a day', () => {
  const recent = { status: 'incomplete', incomplete_reason: 'interrupted', updated_at: at(0.5) }
  assert.equal(statusTone(recent), 'wait')
  assert.equal(statusLabel(recent), '已中断')

  const old = { status: 'incomplete', incomplete_reason: 'interrupted', updated_at: at(2) }
  assert.equal(statusTone(old), 'idle')
  assert.equal(statusLabel(old), '已中断')
})

test('nanosecond timestamps still tell a recent stop from an old one', () => {
  const nanos = (daysAgo) => at(daysAgo).replace('Z', '123456789Z')
  assert.equal(
    statusTone({ status: 'incomplete', incomplete_reason: 'timeout', updated_at: nanos(0.5) }),
    'wait',
  )
  assert.equal(
    statusTone({ status: 'incomplete', incomplete_reason: 'timeout', updated_at: nanos(2) }),
    'idle',
  )
})
