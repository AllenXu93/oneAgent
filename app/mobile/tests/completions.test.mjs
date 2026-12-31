import assert from 'node:assert/strict'
import test from 'node:test'
import { boundCompletionTarget, completionFeed, completionOnly, completionReady, completionRef, completionTarget, completionText, earlierCompletionTurn, localCompletionTarget, readCompletionTurn, shouldShowCompletion } from '../src/lib/completions.ts'
import { createSingleFlight } from '../src/lib/singleFlight.ts'

const event = (id, turn_id, status = 'completed', session = 'mac:codex:abc') => ({
  id, session, turn_id, status, title: '私密标题', machine: 'mac', finished_at: '2026-11-19T12:00:00Z',
})

test('baseline, repeated pages and terminal events across queued turns and machines', () => {
  const feed = completionFeed()
  assert.equal(feed.after, 0)
  assert.deepEqual(feed.consume({ items: [event(1, 'old')], next: 4 }, 100).events, [])
  const first = event(5, 'queued-1')
  const second = event(6, 'queued-2', 'failed')
  assert.deepEqual(feed.consume({ items: [first, second], next: 6 }, 2), { events: [first, second], more: true })
  const remote = event(9, 'queued-1', 'completed', 'remote:1:codex:abc')
  assert.deepEqual(feed.consume({ items: [second, event(7, 'queued-1'), event(8, 'cancel', 'cancelled'), remote], next: 9 }, 100).events, [remote])
  assert.throws(() => feed.consume({ items: [], next: 2 }, 100))
  assert.equal(feed.after, 9)
})

test('notification taps only carry validated identifiers and a terminal status', () => {
  const target = { session: 'mac:1:codex:abc', turn_id: 'turn-1', status: 'failed' }
  assert.deepEqual(completionRef(target.session), { machine: 'mac:1', engine: 'codex', native_id: 'abc' })
  assert.deepEqual(completionTarget({ ...target, url: 'https://mock.invalid', body: 'secret', title: 'secret' }), target)
  assert.equal(completionText(target), 'oneAgent · 任务失败')
  assert.equal(completionOnly(completionRef('mac:1:codex:~oneagent-abcdef0123456789abcdef01')), true)
  assert.equal(completionOnly(completionRef(target.session)), false)
  assert.equal(completionOnly(completionRef('mac:1:codex:~oneagent-abcdef01')), false)
  for (const bad of [{ session: 'single' }, { session: 'm:e:' }, { turn_id: '../new' }, { status: 'cancelled' }, { turn_id: ['a'] }]) {
    assert.equal(completionTarget({ ...target, ...bad }), null)
  }
})

test('a delayed tap expands bounded windows and returns only the target turn', async () => {
  const prompt = { turn_id: 'old', type: 'user' }
  const reply = { turn_id: 'old', type: 'assistant' }
  const later = Array.from({ length: 199 }, () => ({ turn_id: 'new', type: 'assistant' }))
  const records = [prompt, reply, ...later]
  const requests = []
  const read = async tail => {
    requests.push(tail)
    return { next_cursor: 501, events: records.slice(-tail) }
  }
  const page = await readCompletionTurn('old', read)
  assert.deepEqual(requests, [200, 400])
  assert.deepEqual(page.events, [prompt, reply])
  assert.equal(page.checkpoint.limited, false)
  requests.length = 0
  assert.equal(await readCompletionTurn('old', read, page.checkpoint), null)
  assert.deepEqual(requests, [200])
})

test('missing history stops at the window ceiling and cancellation stops the search', async () => {
  const requests = []
  const read = async tail => {
    requests.push(tail)
    return { next_cursor: 9999, events: Array(tail).fill({ turn_id: 'new' }) }
  }
  const page = await readCompletionTurn('missing', read)
  assert.deepEqual(requests, [200, 400, 800, 1600])
  assert.deepEqual(page.events, [])
  assert.equal(page.checkpoint.limited, true)
  requests.length = 0
  assert.equal(await readCompletionTurn('missing', read, undefined, () => requests.length === 0), null)
  assert.deepEqual(requests, [200])
  const pending = await readCompletionTurn('pending', async () => ({ events: null, next_cursor: 1 }))
  assert.deepEqual(pending.events, [])
  assert.equal(pending.checkpoint.limited, false)
})

test('a persistent foreground feed deduplicates adjacent system delivery in either order', () => {
  const feed = completionFeed(10)
  const systemFirst = event(11, 'first')
  assert.equal(feed.claimPresentation(systemFirst), true)
  assert.deepEqual(feed.consume({ items: [systemFirst], next: 11 }, 100).events, [])
  const foregroundFirst = event(12, 'second')
  assert.deepEqual(feed.consume({ items: [foregroundFirst], next: 12 }, 100).events, [foregroundFirst])
  assert.equal(feed.claimPresentation(foregroundFirst), true)
  assert.equal(feed.claimPresentation(foregroundFirst), false)
  assert.deepEqual(feed.consume({ items: [event(13, 'second')], next: 13 }, 100).events, [])
  assert.equal(feed.after, 13)
})

test('app-only devices resume after the stored cursor without replaying the same page', () => {
  const feed = completionFeed(18)
  const fresh = event(19, 'fresh')
  assert.deepEqual(feed.consume({ items: [event(18, 'old'), fresh], next: 19 }, 100).events, [fresh])
  assert.deepEqual(completionFeed(feed.after).consume({ items: [fresh], next: 19 }, 100).events, [])
})

test('only the visible turn or an already read completion stays quiet', () => {
  const item = event(1, 'turn')
  const visible = { scope: 'scope', session: item.session, turns: new Set(['turn']) }
  assert.equal(shouldShowCompletion(item, visible), false)
  assert.equal(shouldShowCompletion({ ...item, turn_id: 'queued' }, visible), true)
  assert.equal(shouldShowCompletion(item, null, item.finished_at), false)
  assert.equal(shouldShowCompletion(item, null), true)
  assert.equal(completionText(item), 'oneAgent · 任务完成')
  assert.equal(completionText(item, item.title), 'oneAgent · 任务完成 · 私密标题')
})

test('local targets require the current connection scope', () => {
  const target = { session: 'mac:codex:abc', turn_id: 'turn-1', status: 'completed' }
  assert.deepEqual(localCompletionTarget({ ...target, local_scope: 's' }, 's'), target)
  assert.equal(localCompletionTarget({ ...target, local_scope: 'other' }, 's'), null)
  assert.equal(localCompletionTarget(target, 's'), null)
  assert.equal(localCompletionTarget({ ...target, local_scope: 's' }, ''), null)
  assert.equal(localCompletionTarget({ ...target, local_scope: 's', turn_id: '../x' }, 's'), null)
})

test('push targets require the exact active registration ID', () => {
  const target = { session: 'mac:codex:abc', turn_id: 'turn-1', status: 'completed' }
  assert.equal(boundCompletionTarget(target, 'mine'), null)
  assert.equal(boundCompletionTarget({ ...target, device_id: 'mine' }, undefined), null)
  assert.equal(boundCompletionTarget({ ...target, device_id: 'other' }, 'mine'), null)
  assert.equal(boundCompletionTarget({ ...target, device_id: ['mine'] }, 'mine'), null)
  assert.deepEqual(boundCompletionTarget({ ...target, device_id: 'mine' }, 'mine'), target)
})

test('manual older windows cross the automatic ceiling and join split turns without replaying other messages', async () => {
  const current = await readCompletionTurn('old', async tail => ({
    previous_cursor: 21, next_cursor: 9999, events: Array(tail - 1).fill({ turn_id: 'new' }),
  }))
  assert.equal(current.checkpoint.before, 21)
  const answer = { turn_id: 'old', type: 'assistant' }
  const prompt = { turn_id: 'old', type: 'user' }
  const page = await earlierCompletionTurn('old', current, async (tail, before) => {
    assert.deepEqual([tail, before], [1600, 21])
    return { previous_cursor: 85, next_cursor: 86, events: [answer, { turn_id: 'new' }] }
  }, () => true)
  assert.deepEqual(page.events, [answer])
  const done = await earlierCompletionTurn('old', page, async () => ({
    previous_cursor: 2, next_cursor: 32, events: [{ turn_id: 'first' }, prompt],
  }), () => true)
  assert.deepEqual(done.events, [prompt, answer])
  assert.equal(done.checkpoint.limited, false)
  await assert.rejects(earlierCompletionTurn('old', page, async () => ({ previous_cursor: 85 }), () => true), /分页/)
  assert.equal(await earlierCompletionTurn('old', page, () => assert.fail(), () => false), null)
})

test('a partial notification transcript does not count as showing the reply', () => {
  const partial = { blocks: [{ kind: 'user' }, { kind: 'tool' }] }
  assert.equal(completionReady(partial), false)
  assert.equal(completionReady(null), false)
  assert.equal(completionReady({ blocks: [...partial.blocks, { kind: 'assistant' }] }), true)
  assert.equal(completionReady({ blocks: [{ kind: 'error' }] }), true)
})

test('a suspended older notification request cannot publish after foreground loading resumes', async () => {
  const flight = createSingleFlight()
  const pending = Promise.withResolvers()
  const page = { events: [], checkpoint: { tail: 1600, cursor: 2001, limited: true, before: 401 } }
  const answer = { turn_id: 'old', type: 'assistant' }
  const displayed = []
  function older(read) {
    return flight.run(async signal => {
      const older = await earlierCompletionTurn('old', page, read, () => !signal.aborted)
      if (older) displayed.push(...older.events)
    })
  }
  const suspended = older(() => pending.promise)
  await Promise.resolve()
  flight.cancel()
  await older(async () => ({ events: [answer], next_cursor: 341 }))
  pending.resolve({ events: [{ ...answer, text: 'outdated' }], next_cursor: 351 })
  await suspended
  assert.deepEqual(displayed, [answer])
})
