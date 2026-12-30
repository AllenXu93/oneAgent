import test from 'node:test'
import assert from 'node:assert/strict'
import { Bot } from '../src/bot.js'
import { assistant } from '../src/assistant.js'
import { oneAgentAdapter } from '../src/oneagent-adapter.js'
import { fleet } from '../src/fleet.js'
import { cliSkill, readSession } from '../skills/oneagent/cli.js'
import { simulated, call } from '../integration/pi-fixture.js'

const uuid = '019abcef-1234-1234-abcd-123456789abc'
const ref = 'mac:codex:' + uuid
const title = 'K8s-Agent 工作台'
const text = 'K8s Agent 工作台 如何了'
const row = { machine: 'mac', engine: 'codex', native_id: uuid, title, status: 'completed' }
const events = Array.from({ length: 20 }, (_, i) => ({
  type: i % 2 ? 'assistant' : 'user',
  ts: '2026-12-30T04:10:00Z',
  turn_id: 't' + Math.floor(i / 2),
  text: [8, 9, 11].includes(i) ? '🌍'.repeat(700) + '验收 Pass ' + i + '中'.repeat(90) : '消息' + i,
}))
function direct(rows = [row]) {
  const calls = []
  const api = fleet(async (path) => {
    calls.push(path)
    if (path.startsWith('/sessions?')) return { sessions: rows }
    if (path.endsWith('all=true')) return { session: ref, events }
    return row
  }, {})
  return { ...api, endpoint: 'demo', calls }
}
function tool(api, question = text, shared = false) {
  const adapter = oneAgentAdapter(api, shared)({ text: question })
  return async (args, name = 'sessions') => {
    const t = adapter.tools.find((t) => t.name === name)
    return JSON.parse((await t.execute('test', args)).content[0].text)
  }
}

test('direct Gateway supports original indices, Unicode keyword excerpts, turn, paging and bounded options', async () => {
  const api = direct()
  const sample = await api.read(ref)
  assert.deepEqual(
    sample.messages.map((m) => m.index),
    [0, 1, 14, 15, 16, 17, 18, 19],
  )
  assert.equal(sample.partial, true)
  assert.equal(sample.next, 2)
  assert.deepEqual(
    (await api.read(ref, { limit: 4 })).messages.map((m) => m.index),
    [0, 1, 18, 19],
  )
  const read = tool(api)
  const opts = { ref, query: 'pass', turn: 't4', limit: '1', chars: '80' }
  const first = await read(opts, 'read_session')
  assert.equal(first.total, 2)
  assert.equal(first.next, 1)
  assert.equal(first.messages[0].index, 8)
  assert.equal(first.messages[0].clipped, true)
  assert.equal(Array.from(first.messages[0].text).length, 80)
  assert.match(first.messages[0].text, /验收 Pass 8/)
  const second = await read({ ...opts, offset: '1' }, 'read_session')
  assert.equal(second.messages[0].index, 9)
  assert.equal(second.next, null)
  assert.equal(second.partial, true)
  assert.equal((await api.read(ref, { offset: '0' })).next, 8)
  assert.equal((await api.read(ref, 't5')).total, 2)
  for (const opts of [{ offset: '-2' }, { limit: 0 }, { chars: 79 }, { chars: 6001 }, { limit: '1e2' }])
    await assert.rejects(api.read(ref, opts))
})

test('lookup recovers natural title, bounded evidence and short UUID without fabricated references', async () => {
  for (const query of [text, 'K8s Agent 工作台', 'K8s', '', title]) {
    const api = direct()
    const result = await tool(api)({ query })
    assert.equal(result.sessions[0].match.by, 'title')
    assert.equal(result.evidence.ref, ref)
    assert.equal(result.evidence.total, 20)
    assert.equal(result.evidence.partial, true)
    assert.equal(api.calls.filter((p) => p.includes('/events')).length, 1)
  }
  const api = direct()
  assert.equal((await api.sessions({ query: '019abce' })).total, 0)
  for (const query of ['019ABCEF', '019abcef-1234', '019abcef1234', ref]) {
    const result = await tool(api, query + '进度如何')({ query })
    assert.equal(result.evidence.ref, ref)
  }
  const explicit = await tool(api, '查一下 ' + ref + ' 的进度')({})
  assert.equal(explicit.evidence.ref, ref)
  const count = api.calls.length
  const error = await tool(api)({ ref: 'mac:codex:019abcef-0000-0000-0000-000000000000' }, 'read_session')
  assert.match(error.error, /禁止补零/)
  assert.equal(api.calls.length, count)
})

test('no automatic read on weak, ambiguous, paginated, listing or explicitly forbidden matches', async () => {
  const other = { ...row, native_id: uuid.slice(0, -1) + 'b' }
  for (const [rows, query, question] of [
    [[{ ...row, title: 'K8s 控制器' }], 'K8s Agent 工作台', text + '，不要读取正文'],
    [[row, other], title, text],
    [[row, other], uuid.slice(0, 8), '019abcef进展'],
    [[row], title, '列出 K8s 工作台会话'],
    [[row], title, 'K8s Agent 工作台如何了，不要读取正文'],
    [Array(21).fill(row), title, text],
  ]) {
    const api = direct(rows)
    const data = await tool(api, question)({ query })
    assert.ok(data.sessions.length)
    assert.ok(!data.evidence)
    assert.ok(api.calls.every((path) => path.startsWith('/sessions?')))
    if (rows.length > 1 || rows[0].title !== title) assert.equal(data.needsConfirmation, true)
  }
})

test('CLI receives structured read options, old CLI can use scoped fallback, unrelated errors propagate', async () => {
  const api = direct()
  const options = { query: '验收; abc', turn: 't4', offset: '0', limit: '2', chars: '90' }
  const expected = {
    ref,
    status: 'completed',
    messages: [{ role: 'assistant', text: '验收; abc', turn_id: 't4', index: 9, clipped: true }],
    next: null,
    partial: false,
    total: 1,
  }
  api.skill = cliSkill('/fake', async (bin, args, { shell }) => {
    assert.equal(shell, false)
    assert.deepEqual(args, [
      'fleet',
      'read',
      ref,
      '--query=验收; abc',
      '--turn=t4',
      '--offset=0',
      '--limit=2',
      '--chars=90',
      '--json',
    ])
    return { stdout: JSON.stringify(expected) }
  })
  const result = await tool(api, text, true)({ ref, ...options }, 'read_session')
  assert.equal(result.messages[0].turn, 't4')
  assert.equal(result.partial, true)
  assert.equal(api.calls.length, 0)
  for (const stderr of ['denied', 'unknown flag: --query']) {
    api.skill = cliSkill('/fake', async () => {
      throw Object.assign(new Error('failed'), { stderr })
    })
    if (stderr === 'denied') {
      await assert.rejects(readSession(api, ref, { query: '验收' }))
      assert.equal(api.calls.length, 0)
    } else assert.equal((await readSession(api, ref, { query: '验收' })).total, 3)
  }
  api.skill = cliSkill('/fake', async () => ({ stdout: JSON.stringify({ ...expected, ref: 'bad' }) }))
  await assert.rejects(readSession(api, ref, { turn: 't4' }), /引用/)
  api.skill = cliSkill('/fake', async () => ({ stdout: '{"sessions":[],"total":0}' }))
  const hit = await tool(api, '019abcef 进展')({ query: '019abcef' })
  assert.equal(hit.sessions[0].ref, ref)
  assert.equal(hit.evidence.error, '未读到正文，无法确认实际进展')
})

for (const failed of [false, true])
  test(
    'shared Pi shows independent lookup and automatic CLI read during execution and replay, failure=' +
      failed,
    async (t) => {
      const gate = Promise.withResolvers(),
        entered = Promise.withResolvers()
      const api = {
        endpoint: 'demo',
        skill: cliSkill('/fake', async (_, args) => {
          if (args[1] === 'sessions')
            return {
              stdout: JSON.stringify({
                sessions: args.includes('--query=K8s') ? [{ ref, title }] : [],
                next: null,
              }),
            }
          assert.deepEqual(args, ['fleet', 'read', ref, '--chars=600', '--json'])
          entered.resolve()
          await gate.promise
          if (failed) throw new Error('secret-must-not-leak')
          return {
            stdout: JSON.stringify({
              ref,
              total: 13,
              next: 2,
              status: 'completed',
              messages: [{ text: '证据'.repeat(800), turn_id: 'abc', index: 12 }],
            }),
          }
        }),
      }
      let rounds = 0,
        result
      const model = simulated((req) => {
        if (++rounds === 1) return [call('sessions', { query: 'K8s Agent 工作台' })]
        result = JSON.stringify(req.messages.at(-1))
        return '核对完成'
      })
      const bot = new Bot({ model, api, shared: true })
      t.after(() => bot.db.close())
      const cfg = { enabled: true, name: 'test' }
      const ask = assistant(bot, cfg)
      const thread_id = ask({ op: 'create', id: 'lookup001' }).thread_id
      const open = { op: 'open', thread_id }
      ask({ op: 'send', id: 'lookup002', thread_id, text })
      await Promise.race([entered.promise, bot.queue.get(thread_id)])
      const live = ask(open).messages[0]
      gate.resolve()
      assert.deepEqual(
        live.operations.map((s) => s.status),
        ['completed', 'running'],
      )
      await bot.queue.get(thread_id)
      assert.equal(rounds, 2)
      assert.match(result, /evidence/)
      assert.doesNotMatch(result, /secret-must-not-leak/)
      const m = ask(open).messages[0]
      assert.equal(m.operations.length, 2)
      assert.equal(m.operations[1].label, '读取会话 · ' + title)
      assert.equal(m.operations[1].status, failed ? 'failed' : 'completed')
      if (!failed) {
        assert.equal(m.operations[1].detail, '1 条消息 · 节选')
        assert.deepEqual(m.sources, [{ ref, title }])
        assert.equal(result.match(/证据/g).length, 300)
      }
      assert.deepEqual(assistant(bot, cfg)(open).messages[0], m)
    },
  )

test('K8S 运维平台 is only confirmed with independent 工作台 evidence in the conversation', async () => {
  for (const confirmed of [true, false]) {
    const api = direct([{ ...row, title: '调研智能体驱动的 K8S 运维平台' }])
    let reads = 0
    api.read = async (id) => {
      reads++
      assert.equal(id, ref)
      return {
        ref,
        total: 14,
        next: 2,
        messages: [
          { role: 'assistant', text: confirmed ? '产出工作台交互稿，等待验收' : '运维平台仍在调研' },
        ],
      }
    }
    const result = await tool(api)({ query: 'K8s' })
    assert.equal(reads, confirmed ? 1 : 2)
    assert.equal(result.evidence.next, 2)
    assert.equal(result.evidence.partial, true)
    const match = result.sessions[0].match
    assert.deepEqual(match.terms, ['K8s'])
    assert.equal(!!result.needsConfirmation, !confirmed)
    assert.equal(match.confidence, confirmed ? 'high' : 'low')
    if (confirmed) assert.deepEqual(match.bodyTerms, ['工作台'])
  }
})

test('broad lists stay broad and keyword fallback pages keep the original scope', async () => {
  const api = direct(Array.from({ length: 23 }, (_, i) => ({ ...row, native_id: 'native' + i })))
  const list = await tool(api, '今天我用 Agent 做了什么')({})
  assert.equal(list.searched, undefined)
  assert.ok(list.day)
  const history = await tool(api, '看今天以前所有会话')({ day: 'all' })
  assert.equal(history.day, null)
  assert.equal(history.total, 23)
  const page = await tool(api)({ query: 'K8s Agent 工作台', offset: '20', machine: 'mac' })
  assert.equal(page.sessions.length, 3)
  assert.equal(page.searched, 'K8s')
  assert.equal(page.needsConfirmation, true)
  assert.equal(page.evidence, undefined)
  assert.ok(api.calls.at(-1).includes('machine=mac'))
})

test('one weak hit without body confirmation is replayed as a read but cannot implicitly authorize a watch', async (t) => {
  const api = direct([{ ...row, title: '调研智能体驱动的 K8S 运维平台' }])
  const model = simulated((req) => {
    if (req.messages.at(-1).role === 'tool') return '候选尚未确认'
    return [
      JSON.stringify(req.messages.at(-1)).includes('盯着')
        ? call('watch_manage', { action: 'add' })
        : call('sessions', { query: 'K8s' }),
    ]
  })
  const bot = new Bot({ model, api, shared: true })
  t.after(() => bot.db.close())
  const cfg = { enabled: true, name: 'test' }
  const ask = assistant(bot, cfg)
  const thread_id = ask({ op: 'create', id: 'weak0001' }).thread_id
  ask({ op: 'send', id: 'weak0002', thread_id, text })
  await bot.queue.get(thread_id)
  const replay = assistant(bot, cfg)
  const m = replay({ op: 'open', thread_id }).messages[0]
  assert.deepEqual(
    m.operations.map((s) => s.status),
    ['completed', 'completed', 'completed'],
  )
  assert.equal(m.operations[2].label, '按关键词补查会话正文')
  assert.match(m.operations[2].detail, /^0 条/)
  assert.match(m.operations[0].detail, /待确认/)
  replay({ op: 'send', id: 'weak0003', thread_id, text: '帮我盯着刚才查到的那个会话' })
  await bot.queue.get(thread_id)
  const last = replay({ op: 'open', thread_id }).messages.at(-1)
  assert.equal(last.operations[0].status, 'failed')
  assert.deepEqual(bot.observer.watches(thread_id), [])
})

test('many historical keyword matches allow only a single corroborated recent read, never override a date', async () => {
  const rows = Array.from({ length: 30 }, (_, i) => ({
    ...row,
    native_id: i ? 'other' + i : uuid,
    title: i ? 'K8s 历史记录' : '调研智能体驱动的 K8S 运维平台',
    updated_at: i ? '2020-01-01T12:00:00Z' : new Date().toISOString(),
  }))
  const api = direct(rows)
  api.read = async (id) => {
    assert.equal(id, ref)
    return { ref, total: 1, messages: [{ role: 'user', text: '设计工作台' }] }
  }
  const result = await tool(api)({ query: 'K8s' })
  assert.equal(result.narrowedFrom, 30)
  assert.equal(result.sessions[0].match.by, 'title+body')
  assert.equal(result.evidence.ref, ref)
  assert.equal(result.needsConfirmation, undefined)
  const dated = await tool(api)({ query: 'K8s', day: '2020-01-01' })
  assert.equal(dated.evidence, undefined)
  rows[1].updated_at = rows[0].updated_at
  const ambiguous = await tool(api)({ query: 'K8s' })
  assert.equal(ambiguous.total, 30)
  assert.equal(ambiguous.evidence, undefined)
})

test('a single weak match is checked inside a long conversation without losing the latest direction', async () => {
  const recent = { ...row, title: '调研智能体驱动的 K8S 运维平台' }
  const history = Array.from({ length: 39 }, (_, index) => ({
    type: index === 38 ? 'user' : 'assistant',
    ts: events[0].ts,
    text:
      index === 14
        ? '长'.repeat(800) + '工作台 [设计稿](/demo/workbench-v0.2.md)'
        : index === 16
          ? '工作台最新设计'
          : index === 38
            ? '现在优先审批'
            : '讨论',
  }))
  const api = fleet(
    async (path) =>
      path.startsWith('/sessions?')
        ? { sessions: [recent] }
        : path.includes('/events?')
          ? { session: ref, events: history }
          : recent,
    {},
  )
  const result = await tool(api)({ query: 'K8s' })
  assert.equal(result.needsConfirmation, undefined)
  assert.equal(result.sessions[0].match.by, 'title+body')
  assert.equal(result.evidence.next, 2)
  assert.equal(result.evidence.total, 39)
  assert.equal(result.evidence.partial, true)
  assert.deepEqual(
    result.evidence.messages.map((m) => m.index),
    [0, 1, 14, 16, 33, 34, 35, 36, 37, 38],
  )
  assert.match(result.evidence.messages[2].text, /workbench-v0.2.md/)
  assert.equal(result.evidence.messages.at(-1).text, '现在优先审批')
  assert.deepEqual(result.evidence.searches, [{ count: 2 }])
  const read = api.read
  api.read = async (id, opts) =>
    opts.query ? { ref: 'other:codex:other', messages: [{ index: 2, text: '工作台' }] } : read(id, opts)
  const mismatch = await tool(api)({ query: 'K8s' })
  assert.equal(mismatch.needsConfirmation, true)
  assert.equal(mismatch.evidence.messages.length, 8)
  assert.equal(mismatch.evidence.searches[0].failed, true)
})

test('daily read retains absolute indices and rejects invalid day or role', async () => {
  const api = direct()
  const day = (await api.read(ref)).messages[0].ts.slice(0, 10)
  const result = await api.read(ref, { day, role: 'assistant', offset: 0, limit: 3 })
  assert.deepEqual(
    result.messages.map((m) => m.index),
    [1, 3, 5],
  )
  assert.equal(result.total, 10)
  assert.equal((await api.read(ref, { day: '2026-01-01' })).total, 0)
  await assert.rejects(api.read(ref, { day: '2026-02-30' }))
  await assert.rejects(api.read(ref, { role: 'system' }))
})

test('daily summaries separate automation, retain mixed threads and resolve only current tool citations', async (t) => {
  const api = direct()
  api.machines = async () => [{ machine: 'mac', online: true }]
  const prefix = 'The following is the Codex agent history whose request action you are assessing.'
  const day = '2026-12-30'
  const ts = day + 'T12:00:00'
  const rows = Array.from({ length: 14 }, (_, i) => ({
    ref: 'mac:codex:' + i,
    title: i === 1 ? 'Business' : 'Guardian review',
    cwd: '/repo',
  }))
  api.activityCatalogue = async ({ archived }) => ({ sessions: archived ? [] : rows })
  api.transcript = async (id) => {
    const msgs = [{ type: 'user', ts, text: prefix, turn_id: 'a' }]
    if (id === rows[1].ref)
      msgs.push(
        { type: 'assistant', text: 'Waiting', ts, turn_id: 'a' },
        { type: 'user', text: 'go ahead', ts: day + 'T12:05:00', turn_id: 'b' },
      )
    return { ref: id, messages: msgs }
  }
  let page
  const model = simulated((r) => {
    if (r.messages.at(-1).role !== 'tool') return [call('fleet_activity', { day })]
    page = JSON.parse(r.messages.at(-1).content)
    return '准备中 [S1] [S999]'
  })
  const bot = new Bot({ api, shared: true, model })
  t.after(() => bot.db.close())
  const req = assistant(bot, { enabled: true, name: 'test' })
  const thread_id = req({ op: 'create', id: 'dailyfixture' }).thread_id
  req({ op: 'send', thread_id, id: 'day-msg-1', text: '回顾一下' })
  await bot.queue.get(thread_id)
  assert.equal(page.automation.approval, 13)
  assert.equal(page.sessions.length, 1)
  assert.equal(page.sessions[0].awaitingReply, true)
  const m = req({ op: 'open', thread_id }).messages[0]
  assert.deepEqual(m.sources, [{ ref: rows[1].ref, title: 'Business' }])
  assert.ok(!m.reading.includes('S999') && !m.reading.includes('S1'))
})

test('tail pages over matched evidence and does not reinterpret the user wording as a date filter', async () => {
  const api = direct()
  const read = tool(api, '今天没新建的会话，查上次验收进度', true)
  const opts = { ref, query: 'pass', role: 'assistant', tail: 'true', limit: '1', chars: '80' }
  const last = await read(opts, 'read_session')
  assert.equal(last.messages[0].index, 11)
  assert.equal(last.next, 1)
  const prior = await read({ ...opts, offset: '1' }, 'read_session')
  assert.equal(prior.messages[0].index, 9)
  assert.equal(prior.next, null)
  assert.equal((await api.read(ref, { ...opts, offset: 42 })).messages.length, 0)
  await assert.rejects(api.read(ref, { tail: 'maybe' }))
  await read({ machine: 'mac' })
  assert.ok(!api.calls.at(-1).includes('day=') && !api.calls.at(-1).includes('basis=started'))
  api.skill = cliSkill('/fake', async () => ({
    stdout: JSON.stringify({ ref, next: null, total: 0, messages: [] }),
  }))
  assert.equal((await readSession(api, ref, opts)).messages[0].index, 11)
})
