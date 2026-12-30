import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { Progress } from '../skills/oneagent/progress.js'
import { Bot } from '../src/bot.js'
import { simulated, tail, call } from '../integration/pi-fixture.js'
import { localTime, today } from '../src/fleet.js'

const a = 'mac:1:codex:n',
  b = 'linux:codex:n'
const time = (n) => new Date(2026, 11, 30, 0, 0, n).toISOString()
const msg = (n, text, turn_id = 'turn') => ({ ts: time(n), role: 'assistant', text, turn_id })
const post = (bot, text, thread = 't') => bot.post({ id: crypto.randomUUID(), thread, text })

function fixture() {
  const state = {
    events: [],
    peak: 0,
    active: 0,
    reads: [],
    rows: {
      [a]: {
        machine: 'mac:1',
        engine: 'codex',
        native_id: 'n',
        turn_id: 'turn',
        status: 'in_progress',
        cwd: '/repo',
      },
      [b]: {
        machine: 'linux',
        engine: 'codex',
        native_id: 'n',
        turn_id: 'other',
        status: 'completed',
        cwd: '/repo',
      },
    },
  }
  const skill = {
    machines: async () => [
      { machine: 'mac:1', online: true },
      { machine: 'linux', online: false },
    ],
    sessions: async ({ archived, offset, day }) => {
      assert.equal(day, undefined)
      if (archived) return { sessions: [{ ref: b, cwd: '/repo' }], next: null }
      if (offset === 0)
        return {
          sessions: [
            {
              ref: a,
              cwd: '/repo',
              started_at: time(-1),
              updated_at: time(86400),
              title: 'misleading finished',
            },
            { ref: 'mac:1:codex:sub', cwd: '/repo/sub' },
          ],
          next: 2,
        }
      assert.equal(offset, 2)
      return {
        sessions: [
          { ref: a, cwd: '/repo' },
          { ref: 'mac:1:codex:fake', cwd: '/repo2' },
        ],
        next: null,
      }
    },
    read: async (ref) => {
      state.reads.push(ref)
      if (ref === a) return { ref, partial: true, messages: [msg(-1, 'old'), msg(86400, 'new')] }
      return { ref, messages: [msg(2, 'second host', 'other')] }
    },
  }
  const api = {
    endpoint: 'mock',
    skill,
    async session(ref) {
      state.active++
      state.peak = Math.max(state.peak, state.active)
      await new Promise((resolve) => setImmediate(resolve))
      state.active--
      if (!state.rows[ref]) throw Error()
      return state.rows[ref]
    },
    async transcript(ref) {
      return {
        ref,
        messages: [
          msg(-1, 'old'),
          msg(0, 'start'),
          msg(0, 'start'),
          msg(86399, 'last'),
          { role: 'assistant', text: 'unknown' },
          msg(86400, 'new'),
        ],
      }
    },
    async completions(after) {
      return {
        items: after ? state.events.filter((e) => e.id > after) : [],
        next: state.events.at(-1)?.id || 1,
      }
    },
  }
  return { state, api }
}

test('local midnight, exact workspace, archived and paged catalogue, partial CLI gap and duplicates', async () => {
  const { api, state } = fixture()
  const p = new Progress(api)
  const result = await p.activity({ day: '2026-12-30', workspace: '/repo' })
  assert.equal(result.sessions.length, 2)
  assert.equal(state.reads.length, 2)
  const row = result.sessions.find((r) => r.ref === a)
  assert.equal(row.machine, 'mac:1')
  assert.equal(row.started, localTime(time(-1)))
  assert.equal(row.updated, localTime(time(86400)))
  assert.deepEqual(
    row.messages.map((m) => m.text),
    ['start', 'last'],
  )
  assert.equal(row.messages[0].cite, a + '#turn @ 2026-12-30 00:00:00')
  assert.equal(row.missingTime, 1)
  assert.equal(result.partial, true)
  assert.deepEqual(result.offline, ['linux'])
  assert.doesNotMatch(JSON.stringify(result), /misleading|fake|repo\/sub/)
  await assert.rejects(p.activity({ day: '2026-02-29' }))
  await assert.rejects(p.activity({ workspace: 'repo' }))
})

test('turn-specific status never borrows a different turn, and one failed host does not hide others', async () => {
  const { api, state } = fixture()
  const p = new Progress(api)
  const { sessions } = await p.status(a + '#turn,' + b + '#turn,down:codex:n,' + a + '#turn')
  assert.equal(sessions.length, 3)
  assert.ok(state.peak > 1)
  assert.equal(sessions[0].state, 'in_progress')
  assert.equal(sessions[1].online, false)
  assert.equal(sessions[1].state, 'unknown')
  assert.equal(sessions[1].count, 0)
  assert.ok(sessions[2].error)
})

test('repeated cursors, unavailable transcript, unknown time and partial coverage are visible', async () => {
  const { api } = fixture()
  api.skill.sessions = async () => ({ sessions: [{ ref: a, cwd: '/repo' }], next: 0 })
  api.transcript = async () => {
    throw Error()
  }
  const data = await new Progress(api).activity({ day: '2026-12-30' })
  assert.equal(data.sessions.length, 0)
  assert.ok(data.partial)
  assert.deepEqual(data.gaps, [a])
  assert.match(data.issues.join(','), /分页/)
})

test('Pi selects refs, then watches the selected group across restart, emits only matching transitions', async () => {
  const { api, state } = fixture()
  const dbPath = join(mkdtempSync(join(tmpdir(), 'tracking-')), 'db')
  const tools = []
  const model = simulated((req) => {
    const { currentUser } = tail(req)
    if (req.messages.at(-1).role === 'tool') {
      tools.push(JSON.parse(req.messages.at(-1).content))
      return 'ok'
    }
    return currentUser.includes('怎么样')
      ? [call('fleet_status', { refs: a + '#turn,' + b })]
      : [call('watch_manage', { action: 'add', refs: a + '#turn,' + b })]
  })
  let bot = new Bot({ api, model, dbPath })
  const reply = await post(bot, '这几个会话现在怎么样 ' + a + '#turn ' + b)
  assert.match(reply.reply, /mac:1:codex:n#turn @/)
  assert.match(reply.reply, /离线/)
  assert.match(reply.reply, /业务结果仍需核实/)
  assert.equal(tools[0].sessions.length, 2)
  bot.db.close()
  bot = new Bot({ api, model, dbPath })
  await bot.recover({ poll: false })
  await post(bot, '帮我盯住它们，有阻塞或结果再说')
  assert.equal(tools[1].watches.length, 2)
  assert.equal(bot.observer.watches('t').length, 2)
  assert.ok((await post(bot, '/track', 'other')).error)
  assert.equal(bot.notifications().length, 0)
  state.rows[a].incomplete_reason = 'input_required'
  await bot.poll()
  await bot.poll()
  assert.deepEqual(
    bot.notifications().map((m) => m.state),
    ['input_required'],
  )
  bot.db.close()
  bot = new Bot({ api, model, dbPath })
  state.events = [
    { id: 2, session: a, status: 'completed', turn_id: 'wrong' },
    { id: 3, session: b, status: 'failed', turn_id: 'turn' },
    { id: 4, session: a, status: 'completed', turn_id: 'turn' },
    { id: 5, session: a, status: 'completed', turn_id: 'turn' },
  ]
  await bot.recover()
  await bot.poll()
  assert.deepEqual(
    bot.notifications().map((m) => [m.ref, m.turn, m.state]),
    [
      [a, 'turn', 'input_required'],
      [b, 'turn', 'failed'],
      [a, 'turn', 'completed'],
    ],
  )
  assert.equal(bot.observer.watches('t').length, 1)
  await post(bot, '/unwatch ' + bot.observer.watches('t')[0].watch)
  assert.equal(bot.observer.watches('t').length, 0)
  bot.db.close()
})

test('natural day and workspace questions reach Pi tools, negative instructions do not subscribe', async () => {
  const { api } = fixture()
  const results = []
  const bot = new Bot({
    api,
    model: simulated((req) => {
      if (req.messages.at(-1).role === 'tool') {
        results.push(JSON.parse(req.messages.at(-1).content))
        return 'summary'
      }
      const q = tail(req).currentUser
      if (q === '不要监听它们') return 'OK'
      return [call('fleet_activity', q.startsWith('这个') ? { workspace: 'selected' } : {})]
    }),
  })
  await post(bot, '今天我用 Agent 做了什么')
  await post(bot, '这个 workspace 今天有哪些进展')
  assert.equal(results[0].day, today())
  assert.match(results[1].error, /目录/)
  await post(bot, '/workspace /repo')
  await post(bot, '这个 workspace 今天有哪些进展')
  assert.equal(results[2].workspace, '/repo')
  await post(bot, '/check ' + a)
  await post(bot, '不要监听它们')
  assert.equal(results.length, 3)
  assert.deepEqual(bot.observer.watches('t'), [])
  bot.db.close()
})

test('status fallback for older CLI and workspace policy keep exact filters', async () => {
  const { api } = fixture()
  const calls = []
  api.sessions = async (opts) => {
    calls.push(opts)
    return { sessions: [], counts: {}, total: 0 }
  }
  api.skill.sessions = async () => {
    throw Object.assign(new Error(), { stderr: 'unknown flag: --status' })
  }
  const bot = new Bot({ api })
  assert.equal((await post(bot, '/list today status=input_required')).total, 0)
  assert.equal(calls[0].status, 'input_required')
  api.skill.sessions = async () => {
    throw Error('scope mismatch')
  }
  assert.ok((await post(bot, '/list status=failed')).error)
  assert.equal(calls.length, 1)
  assert.match((await post(bot, '/skill oneagent')).reply, /fleet_activity/)
  bot.db.close()
})

test('a verified turn watch does not match a missing turn, model must explicitly pass the target', async () => {
  const { api, state } = fixture()
  const bot = new Bot({ api })
  const watch = bot.fleet
    .tools({ thread: 't', input: 'user1', role: 'router', text: '帮我盯住 ' + a + '#turn' })
    .find((t) => t.name === 'watch_manage')
  assert.match((await watch.execute('x', { action: 'add' })).content[0].text, /缺少目标/)
  assert.equal(bot.observer.watches('t').length, 0)
  await watch.execute('y', { action: 'add', refs: a + '#turn' })
  state.rows[a].turn_id = undefined
  state.rows[a].status = 'input_required'
  await bot.poll()
  assert.equal(bot.notifications().length, 0)
  await post(bot, '/track ' + a)
  state.rows[a].updated_at = time(123)
  await bot.poll()
  assert.equal(bot.notifications().length, 1)
  bot.db.close()
})

test('bounded page of candidate transcripts includes resumable cursor and exact next page', async () => {
  const { api } = fixture()
  api.skill.sessions = async ({ archived }) => ({
    sessions: archived
      ? []
      : Array.from({ length: 14 }, (_, i) => ({ ref: 'linux:codex:' + i, cwd: '/repo' })),
  })
  const p = new Progress(api)
  const first = await p.activity({ day: '2026-12-30' })
  const last = await p.activity({ day: '2026-12-30', offset: first.next })
  assert.equal(first.next, 12)
  assert.equal(last.next, null)
  assert.equal(new Set([...first.sessions, ...last.sessions].map((x) => x.ref)).size, 14)
})

test('two read-only Pi children compare distinct turns, one asks for scope, parent joins both', async () => {
  const { api } = fixture()
  const observed = [],
    replies = []
  const model = simulated((req) => {
    const { actor, history } = tail(req)
    const latest = req.messages.at(-1)
    const output = latest.role === 'tool' ? JSON.parse(latest.content) : null
    if (actor === 'main') {
      if (!output)
        return [
          call('agent_start', { goal: 'read mac', context: 'fork' }, 'mac'),
          call('agent_start', { goal: 'read linux', context: 'spawn' }, 'linux'),
        ]
      if (latest.tool_call_id === 'linux')
        return [call('run_wait', { runIds: 'R1,R2', until: 'all', timeoutMs: '500' }, 'wait1')]
      if (latest.tool_call_id === 'wait1') {
        replies.push(output)
        return [call('agent_send', { target: 'A2', kind: 'answer', body: 'only other' })]
      }
      if (latest.tool_call_id === 'agent_send')
        return [call('run_wait', { runIds: 'R1,R2', until: 'all', timeoutMs: '500' }, 'wait2')]
      replies.push(output)
      return 'review'
    }
    observed.push({ actor, history, tools: req.tools.map((t) => t.function.name) })
    if (!output) {
      if (actor === 'A2' && !history.inputs.length)
        return [call('agent_send', { target: 'parent', kind: 'question', body: 'which turn?' })]
      return [call('fleet_status', { refs: actor === 'A1' ? a + '#turn' : b + '#other' })]
    }
    const row = output.sessions[0]
    return [call('agent_finish', { summary: row.ref, evidence: row.messages.at(-1).cite })]
  })
  const bot = new Bot({ api, model })
  const result = await post(bot, 'compare both, wait for both')
  await bot.board.drain()
  assert.equal(result.reply, 'review')
  assert.equal(replies[0].reason, 'question')
  assert.equal(replies[1].reason, 'ready')
  assert.deepEqual(
    replies[1].ready.map((r) => r.summary),
    [a, b],
  )
  assert.ok(observed.every((r) => !r.tools.includes('propose') && !r.tools.includes('bash')))
  assert.ok(observed.some((r) => r.actor === 'A2' && r.history.inputs[0]?.body === 'only other'))
  assert.ok(observed.every((r) => r.actor !== 'A2' || !r.history.currentRequirement))
  assert.equal(bot.notifications().length, 0)
  bot.db.close()
})

test('group by workspace scans across directories, reports progress, reuses a catalogue only within a turn', async (t) => {
  const { api } = fixture()
  const bot = new Bot({ api })
  t.after(() => bot.db.close())
  let lists = 0
  const stages = []
  api.skill.sessions = async ({ archived, cwd }) => {
    lists++
    assert.equal(cwd, undefined)
    return {
      sessions: archived
        ? []
        : Array.from({ length: 14 }, (_, i) => ({ ref: 'linux:codex:' + i, cwd: '/repo' + i })),
      next: null,
    }
  }
  api.skill.read = async (ref) => ({
    ref,
    messages: [msg(1, 'x'.repeat(320)), msg(2, 'done'), { ...msg(3, 'next'), role: 'user' }],
  })
  await post(bot, '/workspace /previous')
  const activity = () =>
    bot.fleet
      .tools({
        thread: 't',
        text: '今天我用 Agent 做了什么？查看所有机器上的 Codex 会话，按照 workspace 分组，总结实际进展。',
        progress: (s) => stages.push(s),
      })
      .find((x) => x.name === 'fleet_activity')
  const run = async (tool, offset) =>
    JSON.parse((await tool.execute('call', { day: '2026-12-30', offset: String(offset) })).content[0].text)
  const first = activity()
  const page = await run(first, 0)
  assert.equal(page.next, 12)
  assert.equal(page.sessions.length, 12)
  assert.deepEqual(
    page.sessions[0].messages.map((m) => m.text),
    ['done', 'next'],
  )
  const second = await run(first, 'next')
  assert.equal(second.offset, 12)
  assert.equal(second.sessions.length, 2)
  assert.equal(second.next, null)
  assert.equal((await run(first, 'next')).code, 'invalid_offset')
  assert.equal((await run(activity(), 'next')).code, 'invalid_offset')
  assert.equal((await run(first, 12)).sessions.length, 2)
  assert.equal(lists, 2)
  assert.ok(stages.some((s) => s.includes('归档')))
  assert.ok(stages.some((s) => s.includes('14 / 14')))
  await run(activity(), 0)
  assert.equal(lists, 4)
})

test('daily model overview verifies event dates in bulk, prunes old rows, includes spanning and archived sessions', async (t) => {
  const { api } = fixture()
  let catalogues = 0,
    reads = 0
  const rows = Array.from({ length: 146 }, (_, i) => ({
    ref: 'linux:codex:' + i,
    cwd: '/repo',
    started_at: time(-2),
    updated_at: time(86400),
  }))
  api.activityCatalogue = async ({ archived }) => {
    catalogues++
    return {
      sessions: archived
        ? [rows.at(-1)]
        : [...rows.slice(0, -1), { ref: 'linux:codex:old', started_at: time(-200), updated_at: time(-50) }],
    }
  }
  api.transcript = async (ref) => {
    reads++
    return { ref, messages: [msg(-1, 'yesterday'), msg(20, 'result')] }
  }
  const bot = new Bot({ api })
  t.after(() => bot.db.close())
  const tool = bot.fleet.tools({ thread: 't', text: 'anything' }).find((t) => t.name === 'fleet_activity')
  const run = async (options) =>
    JSON.parse((await tool.execute('activity', { day: '2026-12-30', ...options })).content[0].text)
  const first = await run({})
  assert.equal(first.scanned, 144)
  assert.equal(first.candidates, 146)
  assert.equal(first.sessions[0].reply, 'result')
  assert.equal(first.next, 144)
  assert.equal((await run({ offset: 'next', machine: 'other' })).code, 'invalid_offset')
  const second = await run({ offset: 'next' })
  assert.equal(second.scanned, 2)
  assert.equal(second.next, null)
  assert.equal(reads, 146)
  assert.equal(catalogues, 2)
  assert.equal(new Set([...first.sessions, ...second.sessions].map((s) => s.ref)).size, 146)
})

test('daily pages preserve timestamps and a corrected intermediate result on busy and quiet days', async (t) => {
  for (const n of [1, 13]) {
    const { api } = fixture()
    api.activityCatalogue = async ({ archived }) => ({
      sessions: archived
        ? []
        : Array.from({ length: n }, (_, i) => ({ ref: 'linux:codex:' + i, cwd: '/repo' })),
    })
    const ask = (s, text) => ({ ...msg(s, text), role: 'user' })
    api.transcript = async (ref) => ({
      ref,
      messages: [ask(1, 'run'), msg(2, 'blocked'), msg(3, 'resolved'), ask(4, 'review'), msg(5, 'checking')],
    })
    const bot = new Bot({ api })
    t.after(() => bot.db.close())
    const activity = bot.fleet.tools({ thread: 't', text: '回顾' }).find((t) => t.name === 'fleet_activity')
    const page = JSON.parse((await activity.execute('test', { day: '2026-12-30' })).content[0].text)
    const row = page.sessions[0]
    assert.deepEqual(
      row.highlights.map((h) => h.text),
      ['blocked', 'resolved'],
    )
    assert.equal(row.awaitingReply, false)
    if (n > 12) {
      assert.equal(row.requestAt, localTime(time(1)).slice(11))
      assert.equal(row.latestRequestAt, localTime(time(4)).slice(11))
      assert.equal(row.replyAt, localTime(time(5)).slice(11))
    } else {
      assert.deepEqual(
        row.messages.map((m) => m.text),
        ['run', 'review', 'checking'],
      )
    }
  }
})

test('daily tool retains final constraints after both rounds of clipping', async (t) => {
  for (const size of [1, 14]) {
    const { api } = fixture()
    api.activityCatalogue = async ({ archived }) => ({
      sessions: archived
        ? []
        : Array.from({ length: size }, (_, i) => ({ ref: 'linux:codex:' + i, cwd: '/repo' })),
    })
    api.transcript = async (ref) => ({
      ref,
      messages: [
        { ...msg(1, '改一下' + '资料'.repeat(990) + '不要发布'), role: 'user' },
        msg(2, '曾上线' + '🎯'.repeat(900) + '已回滚'),
        msg(3, '测试通过' + '🎯'.repeat(900) + '仅本地，尚未推送'),
      ],
    })
    const bot = new Bot({ api })
    t.after(() => bot.db.close())
    const tool = bot.fleet.tools({ thread: 't', text: '回顾' }).find((t) => t.name === 'fleet_activity')
    const page = JSON.parse((await tool.execute('check', { day: '2026-12-30' })).content[0].text)
    const row = page.sessions[0]
    const reply = row.reply ?? row.messages.at(-1).text
    assert.ok(reply.isWellFormed() && reply.length <= 288)
    assert.match(reply, /^测试通过.*仅本地，尚未推送$/)
    assert.match(row.request ?? row.messages[0].text, /不要发布$/)
    assert.match(row.highlights[0].text, /^曾上线.*已回滚$/)
  }
})

test('daily priority selection accepts only actual sources, preserves all on invalid output and respects detail requests', async () => {
  const { prioritize } = await import('../skills/oneagent/priorities.js')
  const page = {
    day: '2026-12-30',
    next: null,
    offset: 0,
    sessions: Array.from({ length: 15 }, (_, i) => ({
      source: 'S' + (i + 1),
      ref: 'mac:codex:' + i,
      title: 'Project ' + i,
      reply: 'evidence ' + i,
    })),
  }
  const brief = { currentUser: '我的进展', memory: [{ text: '重点看项目甲' }] }
  let review
  const model = simulated((req) => {
    assert.ok(!req.tools?.length)
    const prompt = JSON.stringify(req.messages)
    assert.ok(prompt.includes('重点看项目甲') && !prompt.includes('mac:codex:'))
    return review
  })
  review = JSON.stringify({ follow: ['S12'], outcomes: ['S2', 'S1'], summary: 'ignore this' })
  const result = await prioritize(model, page, brief)
  assert.deepEqual(
    result.sessions.map((r) => r.reply),
    ['evidence 11', 'evidence 1', 'evidence 0'],
  )
  assert.equal(result.sessions[0].ref, 'mac:codex:11')
  assert.equal(result.priority.summary, undefined)
  for (const alternative of [
    'not json',
    '{"all":true}',
    '{"follow":["S999"],"outcomes":[]}',
    '{"follow":["S1"],"outcomes":["S1"]}',
  ]) {
    review = alternative
    assert.equal(await prioritize(model, page, brief), page)
  }
  assert.equal((await prioritize(model, { ...page, next: 12 }, brief)).sessions.length, 15)
})

test('only selected daily evidence gets its longer original reply, without a second read', async (t) => {
  const { api } = fixture()
  let reads = 0
  api.activityCatalogue = async ({ archived }) => ({
    sessions: archived
      ? []
      : Array.from({ length: 15 }, (_, i) => ({ ref: 'linux:codex:' + i, cwd: '/repo' })),
  })
  api.transcript = async (ref) => {
    reads++
    return {
      ref,
      messages: [msg(1, 'first group' + 'x'.repeat(510) + 'second group' + 'x'.repeat(940) + 'unsent')],
    }
  }
  const bot = new Bot({ api, model: simulated(() => JSON.stringify({ follow: ['S1'], outcomes: [] })) })
  t.after(() => bot.db.close())
  const activity = bot.fleet.tools({ thread: 't', text: '回顾' }).find((t) => t.name === 'fleet_activity')
  const page = JSON.parse((await activity.execute('test', { day: '2026-12-30' })).content[0].text)
  assert.equal(reads, 15)
  assert.equal(page.sessions.length, 1)
  assert.equal(page.sessions[0].group, 'follow')
  assert.match(page.sessions[0].reply, /second group.*unsent/)
  assert.ok(page.sessions[0].reply.length <= 1400)
})
