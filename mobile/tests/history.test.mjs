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
