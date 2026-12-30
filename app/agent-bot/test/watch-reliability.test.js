import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { Bot } from '../src/bot.js'

const ref = 'mac:codex:work'
function fixture(t) {
  const dbPath = join(mkdtempSync(join(tmpdir(), 'watch-reliability-')), 'test.db')
  const row = {
    machine: 'mac',
    engine: 'codex',
    native_id: 'work',
    state: 'open',
    status: 'in_progress',
    updated_at: 'initial',
  }
  const messages = [],
    items = []
  const api = {
    endpoint: 'demo',
    session: async () => row,
    completions: async (after) => ({
      next: items.at(-1)?.id || 1,
      items: after ? items.filter((r) => r.id > after) : [],
    }),
    transcript: async () => ({ ref, messages }),
  }
  const open = () => new Bot({ dbPath, api })
  let bot = open()
  t.after(() => bot.db.close())
  return {
    row,
    messages,
    items,
    api,
    get bot() {
      return bot
    },
    restart() {
      bot.db.close()
      bot = open()
    },
    notes: () =>
      bot.engine
        .sql('SELECT body FROM feed ORDER BY id')
        .all()
        .map((r) => JSON.parse(r.body)),
  }
}

function final(id, ms) {
  return {
    turn_id: 'history_' + id,
    type: 'assistant',
    text: 'reply ' + id,
    native_message_id: 'codex-turn:' + id,
    ts: new Date(ms).toISOString(),
  }
}

test('native finals are ordered by time, including equal timestamps, late indexing and restart replay', async (t) => {
  const f = fixture(t)
  t.mock.timers.enable({ apis: ['Date'], now: Date.UTC(2026, 0, 1) })
  const start = Date.now()
  await f.bot.observer.track('t', ref)
  t.mock.timers.tick(50)
  f.messages.push(final(2, start + 20), final(1, start + 10), final(3, start + 20))
  await f.bot.poll()
  f.restart()
  f.messages.push(final(4, start + 15), final(3, start + 20), final(0, start - 10))
  f.row.updated_at = 'changed'
  await f.bot.poll()
  f.row.updated_at = 'reindexed'
  await f.bot.poll()
  assert.deepEqual(
    f.notes().map((n) => n.turn),
    ['history_1', 'history_2', 'history_3', 'history_4'],
  )
})

test('a previously delivered snapshot cannot consume a new one-shot review on a continuous watch', async (t) => {
  const f = fixture(t)
  f.row.turn_id = 'a'
  await f.bot.observer.track('t', ref)
  f.row.status = 'completed'
  f.row.state = 'done'
  await f.bot.poll()
  assert.equal(f.notes().length, 1)
  await f.bot.observer.track('t', ref, { followup: '核对下一轮' })
  await f.bot.poll()
  f.restart()
  f.items.push(
    { id: 2, turn_id: 'a', session: ref, status: 'completed' },
    { id: 3, turn_id: 'b', session: ref, status: 'completed' },
  )
  await f.bot.poll()
  f.bot.events.deliver()
  f.restart()
  await f.bot.poll()
  f.bot.events.deliver()
  assert.deepEqual(
    f.notes().map((n) => [n.turn, n.followup]),
    [
      ['a', undefined],
      ['b', '核对下一轮'],
    ],
  )
  assert.equal(f.bot.engine.sql('SELECT count(*) n FROM assistant_jobs').get().n, 1)
  assert.equal(f.bot.observer.watches('t')[0].watch, 'W1')
})

test('slash watch captures a managed completion during target discovery', async (t) => {
  const f = fixture(t)
  f.api.session = async () => {
    if (!f.items.length) f.items.push({ id: 2, turn_id: 'a', session: ref, status: 'completed' })
    return f.row
  }
  const receipt = await f.bot.post({ thread: 't', id: 'm1', text: '/watch ' + ref })
  assert.equal(receipt.watch, 'W1')
  await f.bot.poll()
  assert.deepEqual(
    f.notes().map((n) => n.turn),
    ['a'],
  )
})

test('native late arrivals pre-dating the review do not consume it, including after restart', async (t) => {
  const f = fixture(t)
  t.mock.timers.enable({ apis: ['Date'], now: Date.UTC(2026, 0, 1) })
  const start = Date.now()
  await f.bot.observer.track('t', ref)
  t.mock.timers.tick(100)
  await f.bot.observer.track('t', ref, { followup: 'once' })
  f.restart()
  t.mock.timers.tick(100)
  f.messages.push(final(1, start + 50), final(2, start + 150), final(3, start + 150))
  await f.bot.poll()
  assert.deepEqual(
    f.notes().map((n) => [n.turn, n.followup]),
    [
      ['history_1', undefined],
      ['history_2', 'once'],
      ['history_3', undefined],
    ],
  )
})
