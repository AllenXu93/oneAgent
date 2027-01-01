import assert from 'node:assert/strict'
import test from 'node:test'

import { awaitingNextTurn, dropStarted, settleEchoes, settleSummaryEchoes } from '../src/lib/echoes.ts'

const turn = 'turn_66d091a90d5e43cb0dd20913'
const text = '除了优先级和elastic，别的我认为都没用吧'

function sent(over = {}) {
  return {
    id: 'request-1',
    text,
    at: '2026-11-24T04:07:02.000Z',
    after: '2026-11-24T03:55:00.000Z',
    images: [],
    accepted: true,
    turnID: turn,
    ...over,
  }
}

function event(over = {}) {
  return {
    ts: '2026-11-24T04:07:07.004Z',
    type: 'user',
    turn_id: turn,
    text,
    ...over,
  }
}

const state = (items) => ({ session: 'macbook:claude:5e383e31', items })

test('a running status ahead of the new prompt must not reactivate the previous turn', () => {
  const previous = { key: 'id:turn_old', id: 'turn_old' }
  const sending = sent({ completedKey: previous.key, accepted: false, turnID: undefined })
  const accepted = sent({ completedKey: previous.key })
  assert.equal(awaitingNextTurn([sending], previous), true)
  assert.equal(awaitingNextTurn([accepted], previous), true)
  assert.equal(awaitingNextTurn([accepted], { key: 'id:' + turn, id: turn }), false)
  assert.equal(awaitingNextTurn([accepted], { key: 'native:next' }), false)
  assert.equal(awaitingNextTurn([sent({ afterTurnID: previous.id })], previous), false)
  assert.equal(awaitingNextTurn([{ ...accepted, turnID: previous.id }], previous), false)
  assert.equal(awaitingNextTurn([], previous), false)
})

test('the linked user event replaces its echo', () => {
  const got = settleEchoes(state([sent()]), 'macbook:claude:5e383e31', [event()])
  assert.equal(got.items.length, 0)
})

test('a native line with a canonical placeholder still replaces its echo', () => {
  // The CLI's line reaches the phone before the daemon links it to the managed
  // turn, so it carries the canonical c<ordinal> id instead of the receipt's.
  const got = settleEchoes(state([sent()]), 'macbook:claude:5e383e31', [event({ turn_id: 'c12' })])
  assert.equal(got.items.length, 0)
})

test('a native line without a turn id still replaces its echo', () => {
  const got = settleEchoes(state([sent()]), 'macbook:claude:5e383e31', [event({ turn_id: undefined })])
  assert.equal(got.items.length, 0)
})

test('a message from another oneAgent turn does not replace the echo', () => {
  const got = settleEchoes(state([sent()]), 'macbook:claude:5e383e31', [event({ turn_id: 'turn_other' })])
  assert.equal(got.items.length, 1)
  assert.equal(got.items[0].id, 'request-1')
})

test('an older identical message does not replace the echo', () => {
  const got = settleEchoes(state([sent()]), 'macbook:claude:5e383e31', [
    event({ ts: '2026-11-24T03:40:00.000Z', turn_id: 'c3' }),
  ])
  assert.equal(got.items.length, 1)
})

test('an ambiguous second copy keeps the echo', () => {
  const got = settleEchoes(state([sent()]), 'macbook:claude:5e383e31', [event(), event()])
  assert.equal(got.items.length, 1)
})

test('a message with images matches on its prompt and image count', () => {
  const images = [{ uri: 'one' }, { uri: 'two' }]
  const parts = [
    { type: 'text', text: '看图' },
    { type: 'image' },
    { type: 'image' },
  ]
  const got = settleEchoes(
    state([sent({ text: '看图', images })]),
    'macbook:claude:5e383e31',
    [event({ text: '', parts })],
  )
  assert.equal(got.items.length, 0)
})

test('a send without a receipt yet keeps its echo', () => {
  const got = settleEchoes(state([sent({ accepted: false })]), 'macbook:claude:5e383e31', [event()])
  assert.equal(got.items.length, 1)
})

test('a queued message leaves the queue once its turn appears', () => {
  const queued = { session: 'macbook:claude:5e383e31', items: [{ turnID: turn, text, steerable: true, images: [] }] }
  assert.equal(dropStarted(queued, 'macbook:claude:5e383e31', [event({ message_id: 'm' })]).items.length, 0)
  assert.equal(dropStarted(queued, 'macbook:claude:5e383e31', [event({ turn_id: 'turn_other' })]).items.length, 1)
})

test('queue snapshots follow daemon order, preserve local images and never revive started turns', async () => {
  const { reconcileQueue } = await import('../src/lib/echoes.ts')
  const image = { uri: 'mock://one' }
  const session = 'laptop:engine:native'
  const old = { session, items: [
    { turnID: 'a', images: [image], text: 'photo', steerable: true },
    { turnID: 'removed', images: [], text: 'gone', steerable: false },
  ] }
  const rows = [
    { turn_id: 'started', text: 'old', steerable: false },
    { turn_id: 'b', text: 'other device', steerable: true },
    { turn_id: 'a', text: 'photo', steerable: true, separate_turn: true },
    { turn_id: 'b', text: 'repeat', steerable: false },
  ]
  const current = reconcileQueue(old, session, rows, [{ turn_id: 'started' }])
  assert.deepEqual(current.items, [
    { turnID: 'b', text: 'other device', images: [], steerable: true },
    { turnID: 'a', text: 'photo', images: [image], steerable: false },
  ])
  assert.deepEqual(reconcileQueue(old, 'other', rows, []).items.at(-1).images, [])
  assert.deepEqual(reconcileQueue(current, session, [], []).items, [])
})

test('an indexed message with a reversed clock replaces its echo only past the original position', () => {
  const original = state([sent({ afterPosition: 30 })])
  const late = event({ position: 31, ts: '2026-11-24T02:00:00.000Z' })
  assert.equal(settleEchoes(original, original.session, [late]).items.length, 0)
  assert.equal(settleEchoes(original, original.session, [event({ position: 30 })]).items.length, 1)
})

test('only a confirmed new turn can settle through a summary before the event watch catches up', () => {
  const row = { id: turn, user: text }
  const accepted = state([sent()])
  assert.equal(settleSummaryEchoes(accepted, [row]).items.length, 0)
  assert.equal(settleSummaryEchoes(accepted, [{ ...row, id: 'turn_other' }]), accepted)
  const steered = state([sent({ afterTurnID: turn })])
  assert.equal(settleSummaryEchoes(steered, [row]), steered)
  const pending = state([sent({ accepted: false })])
  assert.equal(settleSummaryEchoes(pending, [row]), pending)
})
