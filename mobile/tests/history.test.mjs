import assert from 'node:assert/strict'
import test from 'node:test'
import { buildTurns } from '../src/lib/turns.ts'

test('prepended pages keep native turns separate and join tools at the boundary', () => {
  const event = (id, type, text, extra = {}) => ({
    message_id: id,
    ts: '2026-11-23T00:00:00Z',
    turn_id: 'c1',
    type,
    text,
    ...extra,
  })
  const live = [
    event('2', 'tool', 'ok', { call_id: 'call-1' }),
    event('3', 'assistant', 'answer one'),
    event('4', 'user', 'prompt two', { turn_id: 'c2' }),
    event('5', 'assistant', 'answer two', { turn_id: 'c2' }),
  ]
  const extended = buildTurns([
    event('0', 'user', 'prompt one'),
    event('1', 'tool', 'pending', { call_id: 'call-1', tool: 'read_file' }),
    ...live,
  ], 'completed')
  assert.equal(extended.length, 2)
  assert.equal(extended[0].blocks.filter(block => block.kind === 'tool').length, 1)
  assert.equal(extended[0].blocks.find(block => block.kind === 'tool')?.tool?.status, 'ok')
  assert.equal(extended[1].key, buildTurns(live, 'completed')[1].key)
})

test('backend turn IDs, order and start survive history overlap and reconnect', () => {
  const start = '2026-12-05T15:00:00Z'
  const event = (position, turn, type, text, ts) => ({
    message_id: `message-${position}`,
    turn_id: `history_${turn}`,
    turn_order: turn,
    turn_started_at: turn === 1 ? start : '2026-12-06T02:00:00Z',
    position,
    type,
    text,
    ts,
  })
  const first = event(1, 1, 'user', 'first question', start)
  const reply = event(2, 1, 'assistant', 'first answer', '2026-12-05T15:04:00Z')
  const automation = event(3, 2, 'assistant', 'scheduled answer', '2026-12-06T02:05:00Z')
  const clipped = buildTurns([automation, reply], 'completed')
  const hydrated = buildTurns([first, reply, automation, reply], 'completed')
  assert.deepEqual(hydrated.map(turn => turn.key), clipped.map(turn => turn.key))
  assert.deepEqual(clipped.map(turn => turn.key), ['id:history_1', 'id:history_2'])
  assert.equal(clipped[0].started, start)
  assert.deepEqual(hydrated[0].blocks.map(block => block.text), ['first question', 'first answer'])
  assert.deepEqual(hydrated[1].blocks.map(block => block.text), ['scheduled answer'])
})
