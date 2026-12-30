import assert from 'node:assert/strict'
import test from 'node:test'
import { buildTurns, needsOlderMessages, projectActiveDrafts } from '../src/lib/turns.ts'
import { applyTranscript, needsWindowReload, reconcileHistoryWindow } from '../src/lib/transcript.ts'
import { createSingleFlight } from '../src/lib/singleFlight.ts'

const eventAt = (position, ts, extra = {}) => ({
  position,
  message_id: `event-${position}`,
  ts,
  turn_id: 'current-turn',
  type: 'assistant',
  ...extra,
})
const transcriptOf = (events, next_cursor, previous_cursor) => ({
  session: 'machine:codex:history',
  status: 'completed',
  events,
  next_cursor,
  previous_cursor,
})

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

test('formal increments use server positions and the cursor instead of event times', () => {
  const first = eventAt(1, '2026-12-09T05:00:00Z')
  const third = eventAt(3, '2026-12-09T04:00:00Z')
  const second = eventAt(2, '2026-12-09T03:00:00Z')
  const current = transcriptOf([first], 30, 22)
  const frame = { events: [third, second], next_cursor: 45 }
  const appended = applyTranscript(current, frame)
  assert.deepEqual(appended.events, [first, second, third])
  assert.equal(appended.previous_cursor, 22)
  assert.strictEqual(applyTranscript(appended, frame), appended)
  assert.strictEqual(applyTranscript(appended, { events: [first], next_cursor: 30 }), appended)
  const filtered = applyTranscript(appended, { next_cursor: 48 })
  assert.equal(filtered.next_cursor, 48)
  assert.strictEqual(filtered.events, appended.events)
})

test('formal updates find their identity when the rendered index differs, and a reset replaces all slots', () => {
  const first = eventAt(1, '2026-12-09T03:00:00Z', {
    parts: [{ type: 'text', text: 'before' }, { type: 'image', status: 'pending' }, { type: 'text', text: 'after' }],
  })
  const answer = eventAt(2, '2026-12-09T04:00:00Z')
  const ready = { ...first, parts: [first.parts[0], { type: 'image', attachment_id: 'attachment', status: 'ready' }, first.parts[2]] }
  const updated = applyTranscript(transcriptOf([first, answer], 30), {
    updates: [{ index: 1, event: ready }],
    next_cursor: 33,
  })
  assert.deepEqual(updated.events, [ready, answer])
  const replacement = eventAt(1, '2026-12-09T02:00:00Z', { message_id: 'replacement' })
  const reset = applyTranscript(updated, { reset: true, events: [replacement], next_cursor: 10, has_earlier: false })
  assert.deepEqual(reset.events, [replacement])
  assert.equal(reset.next_cursor, 10)
  assert.equal(reset.previous_cursor, 0)
  const appended = applyTranscript(updated, { events: [replacement], next_cursor: 35 })
  assert.deepEqual(appended.events, [replacement, answer])
})

test('a sliding tail keeps fetched history and the earlier part of the previous tail', () => {
  const events = Array.from({ length: 7 }, (_, i) => eventAt(i + 1, '2026-12-09T02:00:00Z'))
  const older = { events: events.slice(0, 2), before: 11 }
  const previous = transcriptOf(events.slice(2, 5), 50, 33)
  const same = transcriptOf(events.slice(2, 5), 50, 33)
  assert.strictEqual(reconcileHistoryWindow(previous, same, older), older)
  const sliding = transcriptOf(events.slice(4), 65, 44)
  assert.deepEqual(reconcileHistoryWindow(previous, sliding, older), { events: events.slice(0, 4), before: 11 })
  const reparsed = transcriptOf([{ ...events[4], position: 4 }, events[6]], 80, 77)
  assert.deepEqual(reconcileHistoryWindow(previous, reparsed, older), { events: [], before: 77 })
  const replaced = transcriptOf([{ ...events[4], message_id: 'different-generation' }], 90, 78)
  assert.deepEqual(reconcileHistoryWindow(previous, replaced, older), { events: [], before: 78 })
  const reinserted = transcriptOf(events.slice(4), 90, 77)
  assert.deepEqual(reconcileHistoryWindow(previous, reinserted, older), { events: [], before: 77 })
})

test('a draft in the active indexed turn reuses earlier turns and preserves full projection order', () => {
  const first = eventAt(1, '2026-12-09T08:00:00Z', { turn_id: 'previous-turn', turn_order: 1 })
  const latest = eventAt(2, '2026-12-09T07:00:00Z', { turn_order: 2, type: 'user' })
  const draft = { ts: '2026-12-09T06:00:00Z', turn_id: latest.turn_id, type: 'assistant', text: 'streaming' }
  const formal = buildTurns([first, latest], 'in_progress')
  const live = projectActiveDrafts(formal, [draft], 'in_progress')
  assert.strictEqual(live[0], formal[0])
  assert.deepEqual(live, buildTurns([first, latest, draft], 'in_progress'))
  assert.equal(projectActiveDrafts(formal, [{ ...draft, turn_id: first.turn_id }], 'in_progress'), undefined)
  assert.equal(projectActiveDrafts(formal, [{ ...draft, turn_order: 1 }], 'in_progress'), undefined)
})

test('a polling tick joins a response slower than the polling interval', async () => {
  const flight = createSingleFlight()
  let starts = 0
  let successful = 0
  let respond
  const response = new Promise(resolve => { respond = resolve })
  const work = async signal => {
    starts++
    await response
    if (!signal.aborted) successful++
  }
  const initial = flight.run(work)
  await Promise.resolve()
  assert.strictEqual(flight.run(work), initial)
  assert.equal(starts, 1)
  respond()
  await initial
  assert.equal(successful, 1)
  await flight.run(work)
  assert.equal(starts, 2)
})

test('a canceled poll cannot commit or clear the next foreground request', async () => {
  const flight = createSingleFlight()
  let respond, finish, oldSignal
  const old = flight.run(signal => {
    oldSignal = signal
    return new Promise(resolve => { respond = resolve })
  })
  await Promise.resolve()
  flight.cancel()
  assert.equal(oldSignal.aborted, true)
  const next = flight.run(() => new Promise(resolve => { finish = resolve }))
  respond()
  await old
  assert.strictEqual(flight.run(async () => assert.fail('extra request')), next)
  finish()
  await next
})

test('verified resume keeps indexed history and its checkpoint together', () => {
  const first = eventAt(1, '2026-11-23T00:00:01Z')
  const checkpoint = { cursor: 7, first: first.message_id, count: 1, digest: 'first' }
  const initial = applyTranscript(null, { reset: true, events: [first], next_cursor: 7, checkpoint })
  assert.deepEqual(initial.checkpoint, checkpoint)
  const patch = {
    resumed_from: 7, next_cursor: 8, checkpoint: { ...checkpoint, cursor: 8, count: 2, digest: 'second' },
    updates: [{ index: 0, event: { ...first, text: 'updated' } }],
    events: [eventAt(2, '2026-11-23T00:00:00Z')],
  }
  const next = applyTranscript(initial, patch)
  assert.equal(next.events[0].text, 'updated')
  assert.deepEqual(next.events.map(e => e.position), [1, 2])
  assert.deepEqual(next.checkpoint, patch.checkpoint)
  assert.equal(applyTranscript(next, patch), next)
  assert.throws(() => applyTranscript(null, patch))
  assert.equal(applyTranscript(next, { reset: true, next_cursor: 11 }).checkpoint, undefined)
})

test('actions during an earlier read share one fresh read after the receipt', async () => {
  const flight = createSingleFlight()
  const calls = []
  let finish
  const pending = flight.run(() => new Promise(resolve => { finish = resolve }))
  await Promise.resolve()
  const refresh = () => flight.run(async () => { calls.push('after receipt') }, 'after')
  const first = refresh()
  const second = refresh()
  assert.deepEqual(calls, [])
  finish()
  await Promise.all([pending, first, second])
  assert.deepEqual(calls, ['after receipt'])
})

test('switching conversations drops the pending action refresh', async () => {
  const flight = createSingleFlight()
  let finish
  const pending = flight.run(() => new Promise(resolve => { finish = resolve }))
  await Promise.resolve()
  const refresh = flight.run(async () => assert.fail('stale refresh'), 'after')
  flight.cancel()
  finish()
  await Promise.all([pending, refresh])
})

test('a single visible reply needs its prompt even when tools and usage fill the page', () => {
  const prompt = eventAt(1, '', { type: 'user', text: 'question' })
  const hidden = Array.from({ length: 198 }, (_, i) => eventAt(i + 2, '', {
    type: i % 2 ? 'tool' : 'usage', text: 'ok',
  }))
  const tail = [...hidden, eventAt(200, '', { text: 'working' }), eventAt(201, '', { text: 'answer' })]
  const older = { before: 12, events: [] }
  const needs = (events, page = older) => needsOlderMessages(buildTurns(events, 'completed'), page)
  assert.equal(needs(tail), true)
  assert.equal(needs(hidden), true)
  assert.equal(needs([prompt]), true)
  assert.equal(needs([prompt, ...tail]), false)
  assert.equal(needs([{ ...prompt, text: '', parts: [{ type: 'image' }] }, ...tail]), false)
  assert.equal(needs(tail, { ...older, before: 0 }), false)
  assert.equal(needs(tail, { ...older, pages: 4 }), false)
})

test('a quiet connected watch checks only the tip and reloads on cursor or status changes', async () => {
  const page = transcriptOf([eventAt(1, '')], 12)
  const calls = []
  const probe = async () => { calls.push('probe'); return page }
  assert.equal(await needsWindowReload('verify', true, page, probe), false)
  assert.deepEqual(calls, ['probe'])
  for (const current of [{ ...page, next_cursor: 9 }, { ...page, next_cursor: 14 }, { ...page, status: 'in_progress' }]) {
    assert.equal(await needsWindowReload('verify', true, current, probe), true)
    assert.equal(await needsWindowReload('action', true, current, probe), true)
  }
  calls.length = 0
  assert.equal(await needsWindowReload('initial', true, page, probe), false)
  assert.equal(await needsWindowReload('initial', false, page, probe), true)
  assert.equal(await needsWindowReload('initial', false, null, probe), true)
  assert.equal(await needsWindowReload('silent', true, page, probe), true)
  assert.deepEqual(calls, [])
})

test('a complete replacement drops old pages and their load-more cursor even with a matching reply', () => {
  const reply = eventAt(4, '', { text: 'last reply' })
  const previous = transcriptOf([reply], 42, 18)
  const older = { events: [eventAt(1, '', { text: 'removed' })], before: 8, pages: 1 }
  for (const cursor of [0, undefined]) {
    const complete = transcriptOf([reply], 43, cursor)
    assert.deepEqual(reconcileHistoryWindow(previous, complete, older), { events: [], before: 0 })
  }
})
