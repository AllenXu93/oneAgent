import assert from 'node:assert/strict'
import { mkdtempSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import test from 'node:test'
import { setTimeout as delay } from 'node:timers/promises'
import { Bot } from '../src/bot.js'
import { assistant } from '../src/assistant.js'
import { openStore } from '../src/storage.js'
import { simulated, tail, call } from '../integration/pi-fixture.js'

const settings = { enabled: true, name: 'test', read: () => ({ enabled: true }) }
const ref = 'mac:codex:n'
const setup = (t, opts = {}) => {
  const bot = new Bot({ shared: true, api: { endpoint: 'mock' }, ...opts })
  const request = assistant(bot, settings)
  const create = (id) => request({ op: 'create', id }).thread_id
  const a = create('request1'),
    b = create('request2')
  const open = (thread_id = a, before) => request({ op: 'open', thread_id, before })
  const send = (text, thread_id = a, id = crypto.randomUUID()) => request({ op: 'send', thread_id, id, text })
  const list = (thread) => request({ op: 'list' }).threads.find((item) => item.id === thread)
  const command = async (text, thread = a) => {
    const id = crypto.randomUUID()
    send(text, thread, id)
    await bot.queue.get(thread)
    return open(thread).messages.find((m) => m.id === id)
  }
  t.after(() => bot.db.close())
  return { bot, open, send, command, list, a, b, request }
}

test('snapshot shows queue across pages, same ID retry and isolated errors without repeated queries', async (t) => {
  let reads = 0
  const ready = Promise.withResolvers(),
    gate = Promise.withResolvers()
  const { bot, open, send, list, a, b } = setup(t, {
    api: {
      endpoint: 'mock',
      machines: async () => [],
      sessions: async () => {
        reads++
        ready.resolve()
        await gate.promise
        return { sessions: [] }
      },
    },
  })
  const queued = send('/activity today', a, 'request3').messages[0]
  assert.equal(queued.kind, 'user')
  assert.equal(queued.status, 'queued')
  assert.equal(queued.ahead, 0)
  assert.ok(queued.pending && queued.stage && queued.reply)
  await ready.promise
  send('/activity today', a, 'request3')
  send('/bash pwd', b)
  for (let i = 0; i < 21; i++) send('/todo')
  await bot.queue.get(b)
  assert.equal(list(a).pending, true)
  assert.equal(list(b).pending, false)
  const failed = open(b).messages[0]
  assert.equal(failed.status, 'failed')
  assert.match(failed.reply, /不支持/)
  assert.equal(failed.pending, false)
  assert.ok(!('stage' in failed) && !('ahead' in failed))
  for (let i = 0; i < 4; i++) {
    const page = open()
    assert.equal(page.messages.length, 20)
    assert.equal(page.more, true)
    const last = page.messages.at(-1)
    assert.equal(last.ahead, 21)
    assert.equal(last.status, 'queued')
    assert.match(last.reply, /21/)
    const first = open(a, page.messages[0].seq)
    assert.equal(first.messages.length, 2)
    const current = first.messages[0]
    assert.equal(current.status, 'running')
    assert.equal(current.ahead, 0)
    assert.match(current.stage, /活动会话列表/)
    assert.equal(current.reply, current.stage)
    assert.equal(first.messages[1].ahead, 1)
  }
  assert.equal(reads, 1)
  gate.resolve()
  await bot.queue.get(a)
  assert.equal(reads, 2)
  assert.equal(list(a).pending, false)
  assert.ok(open().messages.every((m) => m.status === 'completed' && !m.pending))
})

test(
  'shared Pi child asks, resumes via /tell and returns as agent/ exactly once',
  { timeout: 8000 },
  async (t) => {
    let parent = 0,
      child = 0,
      notices = 0
    const hold = Promise.withResolvers(),
      report = Promise.withResolvers()
    const model = simulated(async (req) => {
      assert.ok(!req.tools.some((t) => ['bash', 'propose', 'read_document'].includes(t.function.name)))
      const { actor, events, history } = tail(req)
      if (actor !== 'main') {
        if (++child === 1) {
          await hold.promise
          return [call('agent_send', { target: 'parent', kind: 'question', body: 'which repo?' })]
        }
        assert.match(JSON.stringify(history.inputs), /repo-a/)
        return [call('agent_finish', { summary: 'verified', evidence: 'test.js:3' })]
      }
      if (events?.length) {
        if (++notices === 1) return 'which repo?'
        await report.promise
        return 'result received'
      }
      if (++parent === 1) return [call('agent_start', { goal: 'inspect', context: 'spawn' })]
      return 'background'
    })
    const { bot, open, send, command, list, a, b } = setup(t, { model })
    send('start')
    await bot.queue.get(a)
    assert.equal(list(a).active_runs, 1)
    assert.equal(list(a).pending, false)
    assert.equal(list(b).active_runs, 0)
    hold.resolve()
    await bot.board.drain()
    await Promise.all(bot.queue.values())
    assert.equal(list(a).waiting_runs, 1)
    assert.equal(list(a).active_runs, 0)
    assert.equal(list(b).waiting_runs, 0)
    assert.equal(open().messages.at(-1).kind, 'agent')
    assert.match(open().messages.at(-1).reply, /which repo/)
    assert.equal((await command('/tell R1 wrong', b)).status, 'failed')
    const sent = await command('/tell R1 repo-a')
    assert.equal(sent.status, 'completed')
    assert.match(sent.reply, /补充已送达/)
    await bot.board.drain()
    for (let i = 0; i < 100 && notices < 2; i++) await delay(5)
    const active = open().messages.at(-1)
    assert.equal(active.kind, 'agent')
    assert.match(active.id, /^agent\//)
    assert.equal(active.status, 'running')
    assert.ok(active.pending && active.stage && active.ahead === 0)
    assert.equal(list(a).waiting_runs, 0)
    assert.equal(list(a).active_runs, 0)
    assert.equal(list(a).pending, true)
    assert.throws(() => send('spoof', a, active.id), /标识/)
    report.resolve()
    await Promise.all(bot.queue.values())
    for (let i = 0; i < 3; i++) {
      const messages = open().messages.filter((m) => m.kind === 'agent')
      assert.equal(messages.length, 2)
      assert.equal(messages[1].reply, 'result received')
      assert.equal(messages[1].status, 'completed')
      assert.equal(list(a).pending, false)
    }
    assert.deepEqual([parent, child, notices], [2, 2, 2])
    assert.equal(open(b).messages.length, 1)
  },
)

test('shared commands and queued+running counts remain thread-local, cancelled children leave counts', async (t) => {
  const api = {
    endpoint: 'mock',
    machines: async () => [{ machine: 'mac', online: true }],
    session: async () => ({
      machine: 'mac',
      engine: 'codex',
      native_id: 'n',
      cwd: '/repo',
      status: 'in_progress',
      turn_id: 'turn',
    }),
    completions: async () => ({ items: [], next: 1 }),
    sessions: async ({ archived }) => ({ sessions: archived ? [] : [{ ref, cwd: '/repo' }] }),
    transcript: async () => ({
      ref,
      messages: [{ role: 'assistant', turn_id: 'turn', ts: new Date().toISOString(), text: 'evidence' }],
    }),
  }
  const { bot, command, list, a, b } = setup(t, { api, harness: { concurrency: 1 } })
  for (const [cmd, pattern] of [
    ['/runs', /分身/],
    ['/todo', /待办/],
    ['/tasks', /任务/],
    ['/workspace /repo', /repo/],
    ['/workspace', /repo/],
    ['/activity today', /evidence/],
    ['/check ' + ref, /mac:codex:n/],
    ['/track', /W1/],
    ['/watches', /W1/],
    ['/skill oneagent', /fleet_activity/],
  ]) {
    const message = await command(cmd)
    assert.equal(message.status, 'completed', cmd)
    assert.match(message.reply, pattern, cmd)
  }
  for (const cmd of [
    '/bash pwd',
    '/send ' + ref + ' hi',
    '/run repo hi',
    '/confirm bad',
    '/doc test',
    '/search test',
  ]) {
    assert.equal((await command(cmd)).status, 'failed', cmd)
  }
  const gate = Promise.withResolvers()
  bot.agents.execute = async () => {
    await gate.promise
    return { reply: 'late' }
  }
  for (const [thread, key] of [
    [a, 'a1'],
    [a, 'a2'],
    [b, 'b1'],
  ])
    bot.agents.start(thread, 'input', key, { goal: key })
  assert.equal(list(a).active_runs, 2)
  assert.equal(list(b).active_runs, 1)
  assert.equal(list(a).pending, false)
  assert.equal((await command('/cancel R1', b)).status, 'failed')
  for (const id of [2, 1]) assert.equal((await command('/cancel R' + id)).status, 'completed')
  assert.equal(list(a).active_runs, 0)
  assert.equal(list(b).active_runs, 1)
  await command('/cancel R3', b)
  gate.resolve()
  await bot.board.drain()
  assert.equal(list(b).active_runs, 0)
})

test('pre-Harness v1 shared store preserves timestamps, system kinds and legacy replies', async (t) => {
  const dbPath = join(mkdtempSync(join(tmpdir(), 'shared-legacy-')), 'db')
  const db = openStore(dbPath, 'mock', 'personal')
  db.exec(`CREATE TABLE assistant_threads(id TEXT PRIMARY KEY,request TEXT UNIQUE,title TEXT,updated INTEGER,archived INTEGER DEFAULT 0);
    INSERT INTO assistant_threads VALUES('legacy01','request1','legacy',100,0);
    CREATE TABLE assistant_times(id TEXT PRIMARY KEY,at INTEGER);
    INSERT INTO assistant_times VALUES('message1',1234);`)
  const insert = db.prepare("INSERT INTO inbox(id,thread,text,answer) VALUES(?,'legacy01','original',?)")
  for (const id of ['message1', 'watch:goal:1:1', 'watch:4', 'timer:5', 'agent/1'])
    insert.run(id, JSON.stringify({ reply: 'kept' }))
  insert.run('message2', JSON.stringify({ error: 'Authorization: Bearer private-key' }))
  insert.run('message3', 'bad-json')
  db.close()
  const { bot, a, open, list } = setup(t, { dbPath })
  const page = open()
  assert.equal(a, 'legacy01')
  assert.equal(list(a).active_runs, 0)
  assert.equal(list(a).waiting_runs, 0)
  assert.equal(page.messages[0].at, 1234)
  assert.deepEqual(
    page.messages.slice(0, 5).map((m) => m.kind),
    ['user', 'goal', 'watch', 'timer', 'agent'],
  )
  assert.ok(page.messages.slice(0, 5).every((m) => m.reply === 'kept' && m.status === 'completed'))
  assert.ok(page.messages.slice(-2).every((m) => m.status === 'failed' && m.reply))
  assert.doesNotMatch(JSON.stringify(page), /private-key/)
  assert.equal(bot.db.prepare('PRAGMA integrity_check').get().integrity_check, 'ok')
})

test('overview is optional, selected-thread only, and refreshes after queued changes', async (t) => {
  const { a, b, request, open, send, bot } = setup(t)
  const empty = { count: 0, items: [] }
  const overview = { tasks: empty, todos: empty, watches: empty, alarms: empty, runs: empty, memories: empty }
  assert.deepEqual(request({ op: 'create', id: 'request1' }).overview, overview)
  for (const op of ['list', 'settings', 'archive', 'restore', 'rename']) {
    assert.ok(!('overview' in request({ op, thread_id: a, text: 'test' })))
  }
  assert.throws(() => open('unknown1'), /会话不存在/)
  assert.deepEqual(send('/todo session pending').overview, overview)
  await bot.queue.get(a)
  assert.deepEqual(open().overview.todos, {
    count: 1,
    items: [{ id: 'D1', label: 'pending', state: 'open' }],
  })
  assert.deepEqual(open(b).overview, overview)
  assert.deepEqual(open(a, 1).overview, open().overview)
  const disabled = assistant(bot, { enabled: false })
  assert.ok(!('overview' in disabled({ op: 'open', thread_id: a })))
})

test('overview counts all open rows but returns five stable labels, without triggering watches or jobs', (t) => {
  const { bot, a, b, open } = setup(t)
  const sql = (q) => bot.db.prepare(q)
  const goal = sql('INSERT INTO goals(thread,goal,state,updated) VALUES(?,?,?,?)')
  const todo = sql('INSERT INTO session_todos(thread,goal,body,done) VALUES(?,?,?,?)')
  const watch = sql('INSERT INTO watches(thread,ref,turn,target,active) VALUES(?,?,?,?,?)')
  const alarm = sql('INSERT INTO assistant_jobs(thread,due,period,prompt) VALUES(?,?,?,?)')
  const due = 1700000000000
  for (let i = 0; i < 8; i++) {
    const g = goal.run(
      a,
      '任务' + i,
      i === 7 ? 'done' : i === 6 ? 'cancelled' : i === 0 ? 'blocked' : 'waiting',
      i,
    ).lastInsertRowid
    todo.run(a, i === 4 ? g : null, '待办' + i, Number(i === 7))
    watch.run(a, 'mac:codex:' + i, 'turn', '{"followup":"private-instruction"}', Number(i !== 6))
    alarm.run(a, due + 8 - i, i === 7 ? 60000 : 0, '检查' + i)
  }
  goal.run(b, 'other-thread', 'running', 100)
  todo.run(b, null, 'other-thread', 0)
  watch.run(b, 'linux:codex:other-thread', '', '{}', 1)
  alarm.run(b, due - 1, 0, 'other-thread')
  const changes = () => sql('SELECT total_changes() AS n').get().n
  const before = changes()
  const data = open().overview
  assert.deepEqual(Object.keys(data), ['tasks', 'todos', 'watches', 'alarms', 'runs', 'memories'])
  assert.deepEqual(
    Object.values(data).map((r) => r.count),
    [6, 7, 7, 8, 0, 0],
  )
  for (const { count, items } of Object.values(data)) {
    assert.equal(items.length, Math.min(count, 5))
    assert.ok(items.every((item) => item.id && item.label && item.state))
  }
  assert.deepEqual(data.tasks.items[0], { id: 'G1', label: '任务0', state: 'blocked' })
  assert.deepEqual(data.todos.items[2], { id: 'D5', label: 'G5 · 待办4', state: 'open' })
  assert.deepEqual(data.watches.items[0], {
    id: 'W8',
    label: 'mac:codex:7#turn',
    detail: '结束时回查一次',
    state: 'active',
  })
  assert.deepEqual(data.alarms.items[0], { id: 'E8', label: '检查7', state: 'recurring', due: due + 1 })
  assert.doesNotMatch(JSON.stringify(data), /private-instruction|other-thread/)
  assert.deepEqual(
    Object.values(open(b).overview).map((r) => r.count),
    [1, 1, 1, 1, 0, 0],
  )
  assert.deepEqual(open().overview, data)
  assert.equal(changes(), before)
  assert.equal(bot.queue.size, 0)
})

test('overview suppresses credentials, internal follow-up instructions and long user text', (t) => {
  const { bot, a, open } = setup(t)
  const sql = (q) => bot.db.prepare(q)
  sql("INSERT INTO goals(thread,goal,state,summary,updated) VALUES(?,?,'review','private-summary',1)").run(
    a,
    'Authorization: Bearer private-auth',
  )
  sql('INSERT INTO session_todos(thread,body) VALUES(?,?),(?,?)').run(
    a,
    'API_KEY=private-key',
    a,
    'test\n' + '字'.repeat(80),
  )
  sql("INSERT INTO watches(thread,ref,turn,target,active) VALUES(?,?,?,'{}',1)").run(
    a,
    'mac:codex:token=private-ref',
    '',
  )
  sql('INSERT INTO assistant_jobs(thread,due,period,prompt) VALUES(?,1,0,?),(?,2,0,?)').run(
    a,
    '监听 W12 已触发，请读取会话 private-ref 并回答：private-request',
    a,
    'password=private-password',
  )
  const data = open().overview
  assert.doesNotMatch(JSON.stringify(data), /private|请读取|Bearer|API_KEY/)
  assert.equal(data.alarms.items[0].label, '监听 W12 回查')
  assert.equal(data.alarms.items[0].state, 'once')
  assert.equal(data.todos.items[0].label.length, 48)
  assert.doesNotMatch(data.todos.items[0].label, /\n/)
})

test('watch preview shortens only full session and turn UUIDs before screening for credentials', (t) => {
  const { bot, a, open } = setup(t)
  const uuid = '019342ab-9999-7123-8a99-15c8d30104ff'
  const turn = '019342cd-4321-7654-b234-b264f083f081'
  const insert = bot.db.prepare("INSERT INTO watches(thread,ref,turn,target,active) VALUES(?,?,?,'{}',1)")
  insert.run(a, 'mac:codex:' + uuid, '')
  insert.run(a, 'mac:1:codex:' + uuid, turn)
  insert.run(a, 'mac:codex:' + uuid + 'X', turn)
  insert.run(a, 'mac:codex:' + uuid, 'secret-' + turn)
  insert.run(a, 'token=unsafe:codex:' + uuid, turn)
  const previews = open()
    .overview.watches.items.map((item) => item.label)
    .reverse()
  assert.deepEqual(previews, [
    'mac:codex:019342ab…04ff',
    'mac:1:codex:019342ab…04ff#019342cd…f081',
    '会话监听',
    '会话监听',
    '会话监听',
  ])
  assert.equal(bot.observer.watches(a)[1].turn, turn)
})

test('alert stream follows committed answers, suppresses old, archived and repeated events', (t) => {
  const { a, b, bot, request } = setup(t)
  const page = (after) => request({ op: 'notifications', after }).alerts
  const insert = bot.db.prepare('insert into inbox(id,thread,text,answer)values(?,?,?,?)')
  const answer = JSON.stringify({ reply: 'private' })
  insert.run('watch:1', a, 'x', answer)
  const base = page(0)
  assert.deepEqual(base.items, [])
  insert.run('timer:1:3', a, 'x', null)
  insert.run('agent/3', b, 'x', answer)
  insert.run('ordinary', a, 'x', answer)
  insert.run('watch:2', a, 'x', JSON.stringify({ attention: true }))
  const update = bot.db.prepare("update inbox set answer=? where id='timer:1:3'")
  update.run(answer)
  update.run(answer)
  const batch = page(base.next)
  assert.deepEqual(
    batch.items.map((m) => m.kind),
    ['report', 'attention', 'alarm'],
  )
  assert.ok(!JSON.stringify(batch).includes('private'))
  assert.equal(page(batch.next).items.length, 0)
  assert.throws(() => request({ op: 'open', thread_id: b, scope: 'wrong' }))
  request({ op: 'archive', thread_id: b })
  assert.equal(page(base.next).items.length, 2)
})
