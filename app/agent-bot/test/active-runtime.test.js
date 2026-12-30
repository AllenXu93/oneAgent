import test from 'node:test'
import assert from 'node:assert/strict'
import { Bot } from '../src/bot.js'
import { simulated, call } from '../integration/pi-fixture.js'
import { localTime } from '../src/fleet.js'
import { completions } from '../skills/oneagent/completion-monitor.js'
import { prepareOverview } from '../src/assistant-overview.js'
const ref = 'mac:codex:main',
  child = 'mac:codex:worker'
const clone = (x) => JSON.parse(JSON.stringify(x))
test('completion scan excludes children, survives restart, catches a second same-status turn and late feed exactly once', async () => {
  const sessions = [
    { ref, status: 'in_progress' },
    { ref: child, parent_thread_id: 'main', status: 'in_progress' },
    { ref: 'mac:codex:w2', agent_path: '/root/b', status: 'in_progress' },
  ]
  let items = [],
    messages = []
  const api = {
    activityCatalogue: async () => ({ sessions }),
    transcript: async (ref, opts) => ({ ref, messages: opts ? messages.slice(-1) : messages }),
    completions: async () => ({ next: items.at(-1)?.id || 1, items }),
  }
  const initial = await completions(api)
  assert.deepEqual(initial.state.open, [ref])
  const all = await completions(api, undefined, '', undefined, true)
  assert.equal(all.state.open.length, 3)
  sessions.forEach((s) => (s.status = 'completed'))
  const ts = new Date(Date.now() - 5000).toISOString()
  messages = [{ ts, type: 'assistant', text: 'first', turn_id: 'a' }]
  const first = await completions(api, clone(initial.state))
  assert.deepEqual(
    first.answer.sources.map((s) => s.ref),
    [ref],
  )
  assert.equal((await completions(api, clone(all.state))).answer.sources.length, 3)
  assert.equal((await completions(api, clone(first.state))).answer, undefined)
  const before = clone(first.state)
  before.checked = Date.now() - 3000
  before.checkedLocal = localTime(new Date(before.checked).toISOString())
  const later = new Date(Date.now() - 500).toISOString()
  sessions[0].updated_at = localTime(later)
  messages.push({ ts: later, type: 'assistant', text: 'second', turn_id: 'b' })
  const second = await completions(api, before)
  assert.equal(second.answer.sources.length, 1)
  items = [{ id: 2, session: ref, turn_id: 'b', status: 'completed' }]
  const late = await completions(api, clone(second.state))
  assert.equal(late.answer, undefined)
  items.push({ id: 3, session: ref, turn_id: 'c', status: 'completed' })
  sessions[0].status = 'in_progress'
  messages.push(
    { ts: new Date().toISOString(), type: 'assistant', text: 'correct-final', turn_id: 'c' },
    { type: 'assistant', text: 'wrong-new-turn', turn_id: 'd' },
  )
  let input
  const model = {
    model: {},
    streamFn: (_, ctx) => ({
      result: async () => {
        input = JSON.stringify(ctx)
        return { stopReason: 'stop', content: [{ type: 'text', text: 'ok' }] }
      },
    }),
  }
  const third = await completions(api, late.state, '', model)
  assert.match(input, /correct-final/)
  assert.doesNotMatch(input, /wrong-new-turn/)
  assert.deepEqual(third.state.open, [ref])
})
test('explicit watches require opt-in for children and overview isolates live runs', async (t) => {
  const api = {
    endpoint: 'test',
    completions: async () => ({ items: [], next: 1 }),
    session: async () => ({ machine: 'mac', engine: 'codex', native_id: 'worker', parent_thread_id: 'main' }),
  }
  const bot = new Bot({ api })
  t.after(() => bot.db.close())
  const sub = async (opt) => (await bot.observer.track('a', child, opt)).watches[0]
  assert.ok((await sub()).error)
  assert.ok((await sub({ includeSubagents: true })).watch)
  const overview = prepareOverview(bot.engine)
  bot.db.exec("INSERT INTO agent_runs(thread,goal,state) VALUES('a','check','waiting')")
  assert.equal(overview('a').runs.items[0].label, 'check')
  assert.equal(overview('b').runs, undefined)
  bot.db.exec('UPDATE agent_runs SET ended=1')
  assert.equal(overview('a').runs, undefined)
})
test('daily brief is terminal, reuses evidence, preserves refs without old answers or tool payloads', async (t) => {
  const day = '2024-02-03',
    ts = '2024-02-03T12:20:00'
  let reads = 0,
    revision = ts
  const api = {
    endpoint: 'test',
    machines: async () => [],
    activityCatalogue: async ({ archived }) => ({
      sessions: archived
        ? []
        : [
            { ref, status: 'completed', updated_at: revision, title: 'project' },
            { ref: child, subagent: true },
          ],
    }),
    transcript: async (id) => {
      reads++
      assert.equal(id, ref)
      return { ref, messages: [{ ts, role: 'assistant', text: 'dated-evidence', turn_id: 'x' }] }
    },
  }
  const requests = []
  const model = simulated((req) => {
    requests.push(req)
    return req.tools?.length
      ? [call('fleet_activity', { format: 'brief', day })]
      : JSON.stringify({ follow: [['S1', 'fresh-answer']], outcomes: [] })
  })
  const bot = new Bot({ api, model })
  t.after(() => bot.db.close())
  for (let i = 0; i < 3; i++) {
    if (i === 2) revision = '2024-02-04T01:00:00'
    const result = await bot.post({ thread: 'a', id: crypto.randomUUID(), text: '回顾 ' + day })
    assert.match(result.reply, /fresh-answer/)
    assert.equal(requests.length, 2 * i + 2)
    const history = JSON.stringify(requests.at(-2))
    assert.doesNotMatch(history, /dated-evidence|fresh-answer/)
    if (i) assert.ok(history.includes(ref))
    assert.match(JSON.stringify(requests.at(-1)), /dated-evidence/)
    assert.equal(reads, i === 2 ? 2 : 1)
  }
  assert.ok(JSON.stringify(bot.harness.sessions.recall('a')).includes('fresh-answer'))
})

test('five-minute jobs survive a hung call, missed ticks and 288 cycles, old results cannot commit', async (t) => {
  const bot = new Bot({ api: { endpoint: 'test' } })
  t.after(() => bot.db.close())
  const { events } = bot,
    monitor = events.monitors
  const period = 300000,
    first = Date.now()
  const create = (mode) => events.add('a', 'remind', mode, { period, due: first })
  create('reminder')
  const alarm = create('completions')
  monitor.save(alarm, { state: { cursor: 1 }, filter: '' })
  monitor.timeoutMs = 40
  let unblock,
    attempt = 0
  monitor.scan = async (_thread, _mode, _filter, state) => {
    if (++attempt === 1)
      return new Promise((resolve) => {
        unblock = resolve
      })
    if (attempt === 2) throw Error('offline')
    return { state: { cursor: state.cursor + 1 }, answer: { reply: 'new ' + state.cursor } }
  }
  const fire = async (now) => {
    events.tick(now)
    events.tick(now)
    await Promise.all(monitor.running.values())
  }
  for (let i = 0; i < 288; i++) await fire(first + period * i)
  unblock({ state: { cursor: 0 }, answer: { reply: 'late' } })
  await fire(first + period * 300)
  const saved = JSON.parse(bot.engine.sql('SELECT state FROM alarm_monitors').get().state)
  assert.equal(saved.health.checks, 289)
  assert.equal(saved.health.consecutiveFailures, 0)
  assert.equal(saved.cursor, 288)
  assert.equal(saved.health.notices, 287)
  assert.equal(
    bot.engine.sql('SELECT count(*) n FROM assistant_jobs WHERE due=?').get(first + period * 301).n,
    2,
  )
  assert.equal(bot.engine.sql('SELECT count(*) n FROM inbox').get().n, 289 + 287 + 1)
  assert.equal(bot.engine.sql("SELECT count(*) n FROM inbox WHERE answer LIKE '%late%'").get().n, 0)
})

test('direct watch continues through offline poll and multiple completions, without duplicate delivery', async (t) => {
  let seq = 1,
    offline = false
  const api = {
    endpoint: 'test',
    session: async () => ({ machine: 'mac', engine: 'codex', native_id: 'main', status: 'completed' }),
    completions: async (after) => {
      if (offline) throw Error('offline')
      return {
        next: seq,
        items:
          after && after < seq ? [{ id: seq, status: 'completed', turn_id: 'turn' + seq, session: ref }] : [],
      }
    },
  }
  const bot = new Bot({ api })
  t.after(() => bot.db.close())
  const overview = prepareOverview(bot.engine)
  await bot.observer.track('a', ref)
  for (seq = 2; seq <= 11; seq++) {
    offline = seq === 4
    if (offline) {
      await assert.rejects(bot.poll())
      assert.equal(overview('a').watches.items[0].failed, true)
      offline = false
    }
    await bot.poll()
    await bot.poll()
    assert.equal(overview('a').watches.items[0].failed, false)
  }
  assert.equal(bot.engine.sql('SELECT count(*) n FROM feed').get().n, 10)
  assert.equal(bot.observer.watches('a').length, 1)
})

test('completion feed before catalogue and several turns in a tick are retained', async () => {
  let sessions = []
  const api = {
    activityCatalogue: async () => ({ sessions }),
    completions: async () => ({
      next: 3,
      items: [2, 3].map((id) => ({ session: ref, id, turn_id: 't' + id, status: 'completed' })),
    }),
    transcript: async () => ({
      ref,
      messages: [2, 3].map((id) => ({ type: 'assistant', turn_id: 't' + id, text: 'answer' + id })),
    }),
  }
  const first = await completions(api, { cursor: 1 })
  assert.equal(first.answer, undefined)
  sessions = [{ ref, status: 'completed' }]
  const second = await completions(api, clone(first.state))
  assert.equal(second.answer.sources[0].ref, ref)
  assert.deepEqual(second.state.recent[0][1].turns, ['t2', 't3'])
  assert.equal((await completions(api, clone(second.state))).answer, undefined)
})

test('surplus ranked outcomes preserve follow-ups and use only known references', async () => {
  const { brief } = await import('../skills/oneagent/priorities.js')
  const sessions = Array.from({ length: 13 }, (_, i) => ({ source: 'S' + i, ref: 'ref' + i }))
  const plan = {
    follow: [['S12', 'decision']],
    outcomes: sessions.slice(0, 12).map((s) => [s.source, 'result']),
  }
  const config = {
    model: {},
    streamFn: () => ({
      result: async () => ({ stopReason: 'stop', content: [{ type: 'text', text: JSON.stringify(plan) }] }),
    }),
  }
  const run = () => brief(config, { day: '2024-01-01', sessions }, {}, new Map())
  assert.deepEqual([...(await run()).selected], ['S12', 'S0', 'S1', 'S2', 'S3', 'S4', 'S5', 'S6'])
  plan.follow[0][0] = 'S99'
  assert.equal(await run(), undefined)
})

test('stale managed completion cannot turn native commentary into a completion; done can recur', async (t) => {
  const row = { ref, machine: 'mac', engine: 'codex', native_id: 'main', status: 'completed', state: 'open' }
  let msg
  const api = {
    endpoint: 'test',
    session: async () => row,
    completions: async () => ({ items: [], next: 1 }),
    activityCatalogue: async () => ({ sessions: [row] }),
    transcript: async () => ({ ref, messages: [msg] }),
  }
  const bot = new Bot({ api })
  t.after(() => bot.db.close())
  await bot.observer.track('a', ref)
  let state = (await completions(api)).state
  const notices = () => bot.engine.sql('SELECT count(*) n FROM feed').get().n
  for (let i = 1; i <= 2; i++) {
    await new Promise((resolve) => setTimeout(resolve, 5))
    row.state = 'open'
    row.updated_at = localTime(new Date().toISOString())
    msg = {
      type: 'assistant',
      text: 'still working',
      ts: new Date().toISOString(),
      turn_id: 'history_msg_' + i,
    }
    const open = await completions(api, state)
    assert.equal(open.answer, undefined)
    await bot.poll()
    assert.equal(notices(), i - 1)
    row.state = 'done'
    msg.text = 'final'
    row.updated_at = new Date().toISOString()
    const done = await completions(api, open.state)
    assert.equal(done.answer.sources.length, 1)
    state = done.state
    await bot.poll()
    await bot.poll()
    assert.equal(notices(), i)
    assert.equal((await completions(api, state)).answer, undefined)
  }
})

test('two native turns finish and another opens between polls, both monitors keep the actual final words once', async (t) => {
  const row = {
    ref,
    machine: 'mac',
    engine: 'codex',
    native_id: 'main',
    state: 'open',
    status: 'completed',
    updated_at: '2026-01-01 00:00:00',
  }
  let messages = [],
    input,
    full = 0
  const api = {
    endpoint: 'test',
    session: async () => row,
    completions: async () => ({ items: [], next: 1 }),
    activityCatalogue: async () => ({ sessions: [row] }),
    transcript: async (_, opts) => {
      if (opts?.latest) return { ref, partial: true, messages: messages.slice(-1) }
      full++
      return { ref, messages }
    },
  }
  const bot = new Bot({ api })
  t.after(() => bot.db.close())
  await bot.observer.track('a', ref)
  const { state } = await completions(api)
  await new Promise((resolve) => setTimeout(resolve, 10))
  const final = (n, delay) => ({
    type: 'assistant',
    text: 'start' + n + '文'.repeat(3000) + ' end' + n,
    turn_id: 'history_msg_' + n,
    native_message_id: 'codex-turn:' + n,
    ts: new Date(Date.now() - delay).toISOString(),
  })
  messages = [
    final(1, 6),
    final(2, 4),
    { type: 'assistant', text: 'intermediate', turn_id: 'history_msg_3', ts: new Date().toISOString() },
  ]
  row.updated_at = localTime(new Date().toISOString())
  const config = {
    model: {},
    streamFn: (_, ctx) => ({
      result: async () => {
        input = JSON.stringify(ctx)
        return { stopReason: 'stop', content: [{ type: 'text', text: 'ok' }] }
      },
    }),
  }
  const result = await completions(api, state, '', config)
  assert.equal(result.answer.sources.length, 1)
  for (const text of ['start1', 'end1', 'start2', 'end2']) assert.ok(input.includes(text))
  assert.ok(!input.includes('intermediate'))
  assert.equal((await completions(api, clone(result.state))).answer, undefined)
  await bot.poll()
  await bot.poll()
  const events = bot.engine
    .sql('select body from feed order by id')
    .all()
    .map((x) => JSON.parse(x.body))
  assert.deepEqual(
    events.map((x) => x.turn),
    ['history_msg_1', 'history_msg_2'],
  )
  assert.ok(events[0].excerpt.includes('end1'))
  assert.ok(full >= 2)
})

test('CLI skill exposes scoped brief and search flags without allowing option injection', async () => {
  const { cliSkill } = await import('../skills/oneagent/cli.js')
  const calls = []
  const skill = cliSkill('/oneagent', async (file, args, opts) => {
    assert.equal(opts.shell, false)
    calls.push(args)
    return { stdout: JSON.stringify({ sessions: [] }) }
  })
  await skill.sessions({ scope: 'main', workspace: 'build', brief: 'true' })
  assert.deepEqual(calls[0], [
    'fleet',
    'sessions',
    '--scope=main',
    '--workspace=build',
    '--brief',
    '--limit=5',
    '--json',
  ])
  await skill.searchMessages({ query: '--config', day: 'yesterday', scope: 'main', role: 'user' })
  assert.deepEqual(calls[1], [
    'fleet',
    'search',
    '--role=user',
    '--day=yesterday',
    '--scope=main',
    '--json',
    '--',
    '--config',
  ])
})

test('late catalogue indexing catches native final once even when a later turn is active', async () => {
  const ts = new Date(Date.now() - 70_000).toISOString()
  const row = { ref, engine: 'codex', updated_at: localTime(ts), status: 'completed', state: 'open' }
  const api = {
    activityCatalogue: async () => ({ sessions: [row] }),
    completions: async () => ({ items: [], next: 1 }),
    transcript: async () => ({
      ref,
      messages: [
        {
          type: 'assistant',
          text: 'done',
          ts,
          turn_id: 'history_msg_late',
          native_message_id: 'codex-turn:late',
        },
      ],
    }),
  }
  const checked = Date.now() - 30_000
  const first = await completions(api, {
    checked,
    checkedLocal: localTime(new Date(checked).toISOString()),
    baseline: checked - 300000,
    cursor: 1,
  })
  assert.equal(first.answer.sources[0].turn_id, 'history_msg_late')
  assert.equal((await completions(api, first.state)).answer, undefined)
})

test('upgrade catches an unsent native turn on an already reopened session without replaying a delivered turn', async () => {
  const checked = Date.now() - 250000
  const old = checked - 410000,
    late = checked - 331000
  const row = {
    ref,
    engine: 'codex',
    status: 'completed',
    state: 'open',
    updated_at: localTime(new Date(late).toISOString()),
  }
  const messages = [old, late].map((at, i) => ({
    ts: new Date(at).toISOString(),
    type: 'assistant',
    text: 'finish',
    turn_id: 'history_' + i,
    native_message_id: 'codex-turn:' + i,
  }))
  const api = {
    activityCatalogue: async () => ({ sessions: [row] }),
    completions: async () => ({ items: [], next: 1 }),
    transcript: async () => ({ ref, messages }),
  }
  const result = await completions(api, {
    checked,
    checkedLocal: localTime(new Date(checked).toISOString()),
    cursor: 1,
    recent: [[ref, { at: old + 1, ts: old, turns: ['history_0'] }]],
  })
  assert.equal(result.answer.sources[0].turn_id, 'history_1')
  assert.equal((await completions(api, result.state)).answer, undefined)
})

test('a delayed Mac upload outside the overlap is checked once, survives restart and respects registration', async () => {
  const now = Date.now()
  const minute = 60_000
  const stamp = (minutes) => new Date(now - minutes * minute).toISOString()
  const checked = now - 5 * minute
  const row = { ref, engine: 'codex', updated_at: localTime(stamp(20)), started_at: localTime(stamp(40)),
    status: 'completed', state: 'done' }
  let reads = 0
  const api = {
    activityCatalogue: async () => ({ sessions: [row, { ...row, ref: child, parent_thread_id: 'main' }] }),
    completions: async () => ({ items: [], next: 1 }),
    transcript: async (r) => {
      assert.equal(r, ref)
      reads++
      return { ref, messages: [35, 20].map(i => ({
        type: 'assistant', text: 'done', ts: stamp(i), turn_id: 'history_' + i, native_message_id: 'codex-turn:' + i,
      })) }
    },
  }
  const last = { cursor: 1, checked, checkedLocal: localTime(stamp(5)), baseline: now - 30 * minute, open: [] }
  const result = await completions(api, last)
  assert.equal(result.answer?.sources[0]?.turn_id, 'history_20')
  assert.deepEqual(result.state.recent[0][1].turns, ['history_20'])
  assert.equal((await completions(api, clone(result.state))).answer, undefined)
  assert.equal(reads, 1)
  row.updated_at = localTime(stamp(19))
  assert.equal((await completions(api, clone(result.state))).answer, undefined)
  assert.equal(reads, 2)
  assert.equal((await completions(api, (await completions(api)).state)).answer, undefined)
})

test('late upload retry keeps the original window and ignores non-final commentary', async () => {
  const now = Date.now()
  const checked = now - 300000
  const ts = new Date(now - 1800000).toISOString()
  const row = { ref, engine: 'codex', updated_at: localTime(ts), status: 'completed', state: 'done' }
  const message = { type: 'assistant', text: 'done', ts, turn_id: 'history_retry' }
  const api = {
    activityCatalogue: async () => ({ sessions: [row] }),
    completions: async () => ({ items: [], next: 1 }),
    transcript: async () => ({ ref, messages: [message] }),
  }
  const last = { cursor: 1, checked, checkedLocal: localTime(new Date(checked).toISOString()), baseline: now - 3600000 }
  assert.equal((await completions(api, last)).answer, undefined)
  const failed = await completions({ ...api, transcript: async () => { throw new Error('offline') } }, last)
  assert.equal(failed.answer, undefined)
  assert.equal((await completions(api, clone(failed.state))).answer, undefined)
  message.native_message_id = 'codex-turn:retry'
  const recovered = await completions(api, clone(failed.state))
  assert.equal(recovered.answer?.sources[0].turn_id, message.turn_id)
  assert.equal((await completions(api, clone(recovered.state))).answer, undefined)
})
