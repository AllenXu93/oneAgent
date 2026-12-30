import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { Bot } from '../src/bot.js'
import { assistant } from '../src/assistant.js'
import { managementAdapter } from '../src/management.js'
import { schedule, nextCalendar } from '../src/schedule.js'
import { call, simulated, tail } from '../integration/pi-fixture.js'

const ref = 'mac:codex:ab',
  other = 'mac:codex:cd'
const act = (name, args, id) => call(name + '_manage', args, id)
function fixture(t, shared = true) {
  const state = { items: [], refs: [ref], requests: [], calls: [], answers: [], lookups: 0 }
  const api = {
    endpoint: 'mock',
    sessions: async () => ({
      sessions: state.refs.map((ref) => ({ ref, cwd: '/repo' })),
      total: state.refs.length,
    }),
    session: async (value) => {
      state.lookups++
      return {
        machine: 'mac',
        engine: 'codex',
        native_id: value.split(':').at(-1),
        cwd: '/repo',
        status: 'in_progress',
        turn_id: 't1',
      }
    },
    completions: async (after) => ({
      next: state.items.at(-1)?.id || 1,
      items: after ? state.items.filter((x) => x.id > after) : [],
    }),
  }
  const model = simulated((req) => {
    // The semantic reviewer has no tools or transcript. Simulate its own
    // response independently from the router's proposed calls.
    if (!req.tools?.length) {
      assert.equal(req.messages.filter((m) => m.role === 'user').length, 1)
      assert.ok(req.messages.some((m) => m.role === 'system' && JSON.stringify(m).includes('ALLOW')))
      return state.verdict ?? 'ALLOW'
    }
    state.requests.push(req)
    if (req.messages.at(-1).role === 'tool') {
      state.answers = req.messages.slice(-state.calls.length).map((m) => JSON.parse(m.content))
      return 'OK'
    }
    return state.calls.length ? state.calls : 'OK'
  })
  const dbPath = join(mkdtempSync(join(tmpdir(), 'manage-')), 'test.db')
  let bot, app
  function start() {
    bot = new Bot({ shared, api, model, dbPath })
    if (shared) app = assistant(bot, { enabled: true, name: 'test' })
  }
  start()
  const create = (id) => (shared ? app({ op: 'create', id }).thread_id : id)
  const a = create('thread01'),
    b = create('thread02')
  const view = (thread = a) => app({ op: 'open', thread_id: thread })
  const ask = async (text, calls, thread = a, id = crypto.randomUUID()) => {
    state.calls = calls
    state.answers = []
    const reply = await bot.post({ id, text, thread })
    assert.match(reply.reply || '', /^OK/, JSON.stringify(reply))
    return state.answers
  }
  const run = async (text, name, args, thread = a) => (await ask(text, [act(name, args)], thread))[0]
  const restart = async () => {
    bot.db.close()
    start()
    await bot.recover({ poll: false })
  }
  t.after(() => bot.db.close())
  return {
    get bot() {
      return bot
    },
    a,
    b,
    state,
    ask,
    run,
    view,
    restart,
  }
}

test('one natural request creates a todo and a literal reminder, persists and fires once without model', async (t) => {
  const f = fixture(t)
  const text = '把核对发布列入待办，半小时后提醒我核对发布'
  const calls = [
    act('todo', { action: 'add', body: '核对发布' }),
    act('alarm', { action: 'add', when: '半小时后', body: '核对发布', mode: 'reminder' }),
  ]
  const before = Date.now()
  const [todo, alarm] = await f.ask(text, calls, f.a, 'combined')
  assert.equal(todo.id, 'D1')
  assert.equal(alarm.id, 'E1')
  assert.ok(alarm.due >= before + 1800000 && alarm.due <= Date.now() + 1800000)
  await f.ask(text, calls, f.a, 'combined')
  await f.ask(text, calls)
  assert.equal(f.view().overview.todos.count, 1)
  assert.equal(f.view().overview.alarms.count, 1)
  assert.equal(f.view(f.b).overview.todos.count, 0)
  await f.restart()
  const n = f.state.requests.length
  f.bot.events.tick(alarm.due - 1)
  assert.equal(f.view().overview.alarms.count, 1)
  f.bot.events.tick(alarm.due)
  f.bot.events.tick(alarm.due + 1)
  assert.equal(f.view().overview.alarms.count, 0)
  assert.equal(f.view().messages.filter((m) => m.kind === 'timer').length, 1)
  assert.equal(f.view().messages.at(-1).reply, '提醒 · 核对发布')
  assert.equal(f.state.requests.length, n)
})

test('task todos, edit, finish, reopen, delete, no ID reuse, version and scope checks', async (t) => {
  const f = fixture(t)
  f.bot.board.paused = true
  f.bot.board.create(f.a, ['release'])
  const todo = (text, args, thread) => f.run(text, 'todo', args, thread)
  const v = f.bot.board.version(f.a, 'G1')
  assert.equal(
    (await todo('给 G1 加个待办：补单测', { action: 'add', target: 'G1', body: '补单测' })).taskId,
    'G1',
  )
  assert.equal(
    (await todo('在 D1 下添加待办，测恢复', { action: 'add', target: 'D1', body: '测恢复' })).parent,
    'D1',
  )
  assert.ok((await todo('删除待办 D1', { action: 'delete', id: 'D1' })).error)
  assert.ok((await todo('删除待办 D1', { action: 'delete', id: 'D1' }, f.b)).error)
  assert.equal(
    (await todo('将 D2 改成测断电', { action: 'update', body: '测断电', id: 'D2' })).body,
    '测断电',
  )
  assert.equal((await todo('测断电已经做完了', { action: 'done', id: 'D2' })).done, 1)
  assert.equal((await todo('重新打开 D2', { action: 'open', id: 'D2' })).done, 0)
  assert.equal((await todo('删除待办 D2', { action: 'delete', id: 'D2' })).deleted, true)
  assert.equal((await todo('新增待办 发报告', { action: 'add', body: '发报告' })).id, 'D3')
  assert.equal((await todo('看看 G1 下有哪些待办', { action: 'list', target: 'G1' })).count, 1)
  assert.equal((await todo('我的待办有哪些', { action: 'list' }, f.b)).count, 0)
  assert.ok(f.bot.board.version(f.a, 'G1') > v)
  assert.equal(f.view().overview.todos.count, 2)
})

test('calendar inquiry reads todos at fire time and cannot modify them, alarm list and cancellation isolated', async (t) => {
  const f = fixture(t)
  const a = await f.run('每天上午九点帮我总结待办', 'alarm', {
    action: 'add',
    when: '每天上午九点',
    body: '总结待办',
    mode: 'query',
  })
  assert.equal(new Date(a.due).getHours(), 9)
  assert.equal(a.period, 86400000)
  const r = await f.run('十分钟后提醒我查看待办', 'alarm', {
    action: 'add',
    when: '十分钟后',
    body: '查看待办',
  })
  assert.equal(r.mode, 'reminder')
  assert.equal((await f.run('我有哪些闹钟', 'alarm', { action: 'list' })).items.length, 2)
  assert.ok((await f.run('取消闹钟 E1', 'alarm', { action: 'cancel', id: 'E1' }, f.b)).error)
  assert.equal((await f.run('取消查看待办的提醒', 'alarm', { action: 'cancel', id: 'E2' })).cancelled, 'E2')
  f.state.calls = [act('todo', { action: 'list' }, 'read'), act('todo', { action: 'add' }, 'bad')]
  f.bot.events.tick(a.due)
  await Promise.all(f.bot.queue.values())
  assert.equal(f.state.answers[0].count, 0)
  assert.ok(f.state.answers[1].error)
  const request = f.state.requests.at(-2)
  assert.ok(
    !request.tools.some((t) =>
      ['watch_manage', 'fleet_watch', 'alarm_manage', 'bash', 'propose'].includes(t.function.name),
    ),
  )
  assert.equal(f.view().overview.todos.count, 0)
  assert.ok(f.view().overview.alarms.items[0].due > a.due)
  assert.equal((await f.run('停止 E1', 'alarm', { action: 'cancel', id: 'E1' })).cancelled, 'E1')
})

test('model chooses a subset of earlier results, never an inferred target, and can adjust alerts', async (t) => {
  const f = fixture(t)
  f.state.refs = [ref, other]
  await f.ask('列出会话', [call('sessions')])
  await f.ask('聊点别的', [])
  const ask = '后边那条要是有风吹草动，劳驾叫我一声'
  assert.ok((await f.run(ask, 'watch', { action: 'add' })).error)
  const created = await f.run(ask, 'watch', { action: 'add', refs: other, notify: 'progress' })
  assert.equal(created.watches[0].ref, other)
  assert.equal(created.watches[0].progress, true)
  assert.equal(f.view().overview.watches.count, 1)
  await f.restart()
  const list = () => f.run('Which ones?', 'watch', { action: 'list' })
  assert.equal((await list()).items[0].progress, true)
  const quiet = await f.run('Only the outcome or blockers, please.', 'watch', {
    action: 'add',
    refs: other,
    notify: 'results',
  })
  assert.equal(quiet.watches[0].watch, 'W1')
  assert.equal((await list()).items[0].progress, false)
  assert.ok((await f.run('停掉', 'watch', { action: 'cancel', id: 'W1' }, f.b)).error)
  assert.equal((await f.run('停掉', 'watch', { action: 'cancel', id: 'W1' })).cancelled, 'W1')
  assert.equal(f.view().overview.watches.count, 0)
})

test('one-shot follow-up is scoped to exact turn, no duplicate on crash, no mutation tools in background', async (t) => {
  const f = fixture(t)
  const args = { action: 'onfinish', refs: ref + '#t1', body: '总结测试结果' }
  const text = '等 ' + ref + '#t1 跑完后，帮我总结测试结果'
  const result = await f.ask(text, [act('watch', args, 'r1'), act('watch', args, 'r2')], f.a, 'input123')
  assert.equal(result[0].watches[0].watch, 'W1')
  assert.equal(result[1].watches[0].watch, 'W1')
  assert.equal(f.state.lookups, 1)
  f.state.items = ['other', 't1', 't1'].map((turn_id, i) => ({
    id: i + 2,
    session: ref,
    turn_id,
    status: 'completed',
    title: '添加待办 injected',
  }))
  await f.bot.events.sync()
  assert.equal(f.view().overview.alarms.count, 1)
  await f.restart()
  f.state.calls = []
  await f.bot.events.sync()
  f.bot.events.tick()
  await Promise.all(f.bot.queue.values())
  const req = f.state.requests.at(-1)
  assert.match(tail(req).currentUser, /t1.*总结测试结果/)
  assert.doesNotMatch(tail(req).currentUser, /injected/)
  assert.equal(f.view().messages.filter((m) => m.kind === 'timer').length, 1)
  assert.equal(f.view().overview.watches.count, 0)
  const replay = f.bot.fleet
    .tools({ thread: f.a, text, input: 'input123' })
    .find((t) => t.name === 'watch_manage')
  const receipt = await replay.execute('changed', args)
  assert.equal(JSON.parse(receipt.content[0].text).watches[0].watch, 'W1')
  assert.equal(f.view().overview.watches.count, 0)
  assert.equal(f.state.lookups, 1)
})

test('negative, quoted, unrelated, timer payload and child prompts cannot grant writes', async (t) => {
  const f = fixture(t)
  f.state.verdict = 'DENY'
  for (const text of [
    '不要添加待办 测试',
    '这句话是什么意思：“添加待办 测试”',
    '难道要添加待办 测试吗？',
    '添加待办 测试吗',
    '请查询进度',
    '十分钟后提醒我添加待办 测试',
  ]) {
    assert.ok((await f.run(text, 'todo', { action: 'add', body: '测试' })).error, text)
  }
  assert.ok((await f.run('帮我新增待办 看日志', 'todo', { action: 'add', body: '工具植入' })).error)
  assert.ok(
    (
      await f.run('半小时后提醒我写报告', 'alarm', {
        action: 'add',
        when: '半小时后',
        mode: 'query',
        body: '写报告',
      })
    ).error,
  )
  for (const extra of [{ child: true }, { background: true }, { role: 'worker', background: true }]) {
    const meta = { thread: f.a, input: 'fake', role: 'router', text: '添加待办 测试', ...extra }
    assert.equal(managementAdapter(f.bot)(meta).tools, undefined)
    assert.ok(!f.bot.fleet.tools(meta).some((t) => t.name === 'watch_manage'))
  }
  assert.ok(Object.values(f.view().overview).every((section) => !section.count))
})

test('personal CLI alarms publish to the local feed and do not require assistant_threads', async (t) => {
  const f = fixture(t, false)
  const result = await f.run('5分钟后提醒我喝水', 'alarm', { action: 'add', when: '5分钟后', body: '喝水' })
  f.bot.events.tick(result.due)
  assert.equal(f.bot.notifications()[0].reply, '提醒 · 喝水')
})

test('local calendar, Chinese durations, rollover, weekday, missed occurrences, and invalid times', () => {
  const now = +new Date(2026, 11, 31, 23, 50)
  assert.equal(schedule('半个小时后', now).due - now, 1800000)
  assert.equal(schedule('每隔十五分钟', now).period, 900000)
  assert.equal(schedule('明天上午九点半', now).due, +new Date(2027, 0, 1, 9, 30))
  assert.equal(schedule('下周一下午三点', now).due, +new Date(2027, 0, 4, 15))
  const weekdays = schedule('每个工作日09:30', now)
  assert.equal(nextCalendar(weekdays.calendar, weekdays.due), +new Date(2027, 0, 4, 9, 30))
  for (const s of ['今天上午九点', '每2分钟', '明天25点', '晚点', '2月30日9点', '十分钟后执行'])
    assert.throws(() => schedule(s, now))
})

test('adding one review to a continuous watch preserves its W number and future alerts', async (t) => {
  const f = fixture(t)
  const added = await f.run('盯住' + ref, 'watch', { action: 'add', refs: ref })
  assert.equal(added.watches[0].watch, 'W1')
  const once = await f.run('它跑完后帮我总结测试结果', 'watch', {
    action: 'followup',
    refs: ref,
    body: '总结测试结果',
  })
  assert.equal(once.watches[0].watch, 'W1')
  f.state.items = ['t1', 't2'].map((turn_id, i) => ({
    id: i + 2,
    session: ref,
    turn_id,
    status: 'completed',
  }))
  await f.bot.events.sync()
  assert.equal(f.view().overview.alarms.count, 1)
  assert.equal(f.view().overview.watches.count, 1)
  assert.equal(f.bot.observer.watches(f.a)[0].followup, undefined)
})

test('a reminder to cancel or a negated request never cancels the existing item', async (t) => {
  const f = fixture(t)
  await f.run('十分钟后提醒我开会', 'alarm', { action: 'add', when: '十分钟后', body: '开会' })
  f.state.verdict = 'DENY'
  for (const text of [
    '不要取消 E1',
    '暂时不取消 E1',
    '别再取消 E1',
    '明天提醒我取消 E1',
    '“取消 E1”',
    '取消 E1 吗？',
  ]) {
    assert.ok((await f.run(text, 'alarm', { action: 'cancel', id: 'E1' })).error, text)
  }
  assert.equal(f.view().overview.alarms.count, 1)
})

const continueWatching = '行你跟进一下、及时给我汇报进展和卡点就好'

test('watch the last conversation after it finished, persist progress and notify once per transition', async (t) => {
  const f = fixture(t)
  const api = f.bot.engine.api
  const session = await api.session(ref)
  session.status = 'completed'
  session.updated_at = '2026-01-01T00:00:00Z'
  api.session = async () => session
  api.read = async () => ({
    ref,
    status: 'completed',
    total: 19,
    next: 2,
    partial: true,
    messages: [{ role: 'assistant', text: '已完成设计' }],
  })
  const events = []
  let reads = 0
  api.transcript = async (value, opts) => {
    assert.equal(value, ref)
    assert.deepEqual(opts, { latest: true })
    reads++
    return { ref, messages: events }
  }
  await f.ask('上次做的工作如何了', [call('read_session', { ref })])
  const [receipt, retry] = await f.ask(continueWatching, [
    act('watch', { action: 'add', refs: ref, notify: 'progress' }, 'first'),
    act('watch', { action: 'add', refs: ref, notify: 'progress' }, 'again'),
  ])
  assert.equal(receipt.watches[0].watch, 'W1')
  assert.equal(receipt.watches[0].progress, true)
  assert.equal(retry.watches[0].watch, 'W1')
  await f.bot.events.sync()
  assert.equal(reads, 0)
  assert.equal(f.view().overview.watches.count, 1)
  const notes = () => f.view().messages.filter((m) => m.kind === 'watch')
  assert.equal(notes().length, 0)
  await f.restart()
  await new Promise((resolve) => setTimeout(resolve, 5))
  session.status = 'in_progress'
  session.turn_id = 't2'
  session.activity_at = new Date().toISOString()
  events.push({ type: 'assistant', text: '实现了审批详情', turn_id: 't2', ts: session.activity_at })
  await f.bot.events.sync()
  await f.bot.events.sync()
  assert.equal(reads, 1)
  assert.equal(notes().length, 1)
  assert.match(notes()[0].reply, /实现了审批详情/)
  assert.equal(notes()[0].sources[0].ref, ref)
  await f.restart()
  await f.bot.events.sync()
  assert.equal(notes().length, 1)
  session.status = 'incomplete'
  session.incomplete_reason = 'input_required'
  await f.bot.events.sync()
  await f.bot.events.sync()
  assert.equal(notes().length, 2)
  assert.match(notes().at(-1).text, /需要你回答/)
  delete session.incomplete_reason
  session.status = 'completed'
  f.state.items = [{ id: 2, session: ref, turn_id: 't2', status: 'completed' }]
  await f.bot.events.sync()
  await f.bot.events.sync()
  assert.equal(notes().length, 3)
  assert.match(notes().at(-1).text, /本轮运行完成/)
  assert.equal(f.view().overview.watches.count, 1)
  assert.equal((await f.run('取消监听 W1', 'watch', { action: 'cancel', id: 'W1' })).cancelled, 'W1')
  assert.equal(f.view().overview.watches.count, 0)
})

test('watch execution never reads prompt text and never guesses a ref, even with a selected group', async (t) => {
  const f = fixture(t)
  f.bot.fleet.choose(f.a, ref)
  const { watchTools } = await import('../skills/oneagent/watch-tools.js')
  const [watch] = watchTools(
    f.bot.fleet,
    {
      thread: f.a,
      role: 'router',
      input: 'req',
      get text() {
        throw Error('prompt accessed')
      },
    },
    () => {},
  )
  const run = async (args) => JSON.parse((await watch.execute('watch', args)).content[0].text)
  for (const args of [
    { action: 'add' },
    { action: 'add', refs: ref, notify: 'x' },
    { action: 'bad' },
    { action: 'cancel' },
    { action: 'add', refs: 'broken' },
  ]) {
    assert.ok((await run(args)).error)
  }
  assert.equal(f.view().overview.watches.count, 0)
  const bad = await run({ action: 'add', refs: ref + '#history_msg_deadbeef' })
  assert.ok(bad.watches[0].error)
  assert.equal(f.view().overview.watches.count, 0)
  const ok = await run({ action: 'add', refs: ref })
  assert.equal(ok.watches[0].watch, 'W1')
  assert.equal(ok.watches[0].progress, false)
})
test('a changed gateway identity or inaccessible target never receives a watch', async (t) => {
  const f = fixture(t)
  f.bot.engine.api.session = async (value) => {
    if (value === other) throw Error('not available')
    return { machine: 'elsewhere', engine: 'codex', native_id: 'ab' }
  }
  const r = await f.run('Both', 'watch', { action: 'add', refs: ref + ',' + other })
  assert.equal(r.watches.length, 2)
  assert.ok(r.watches.every((w) => w.error && !w.watch))
  assert.equal(f.view().overview.watches.count, 0)
})

test('multiple goals have independent lists, times, scope, pause and close after restart', async (t) => {
  const f = fixture(t)
  const [a, b] = await f.ask('分开跟进两件事，不启动执行。北岸、南城。', [
    act('task', { action: 'add', body: '北岸' }, 'a'),
    act('task', { action: 'add', body: '南城' }, 'b'),
  ])
  assert.deepEqual([a.state, b.state], ['waiting', 'waiting'])
  const [x, y] = await f.ask('北岸和南城各记一个验收。', [
    act('todo', { action: 'add', target: a.id, body: '验收' }, 'x'),
    act('todo', { action: 'add', target: b.id, body: '验收' }, 'y'),
  ])
  assert.notEqual(x.id, y.id)
  const add = (taskId) => ({
    action: 'add',
    taskId,
    mode: 'query',
    body: '查询进展',
    when: '15:00',
    weekdays: '2,4',
  })
  const [j, k] = await f.ask('两边都在周二周四下午三点查进展', [
    act('alarm', add(a.id), 'j'),
    act('alarm', add(b.id), 'k'),
  ])
  assert.deepEqual(j.calendar.days, [2, 4])
  assert.notEqual(j.id, k.id)
  assert.ok(f.view().overview.alarms.items[0].label.includes(a.id))
  assert.ok((await f.run('取消', 'alarm', { action: 'cancel', id: j.id }, f.b)).error)
  assert.ok((await f.run('把它归到北岸', 'todo', { action: 'add', target: a.id, body: '验收' }, f.b)).error)
  assert.ok((await f.run('结束北岸', 'task', { action: 'done', id: a.id })).error)
  const pause = await f.run('北岸的先搁置', 'alarm', { action: 'pause', id: j.id })
  assert.ok(pause.paused)
  await f.restart()
  const change = await f.run('北岸改为每小时', 'alarm', {
    id: j.id,
    action: 'reschedule',
    everyMinutes: '60',
  })
  assert.equal(change.period, 3600000)
  assert.ok(change.paused)
  assert.equal(f.view().overview.alarms.items.find((r) => r.id === j.id).state, 'paused')
  const resume = await f.run('恢复', 'alarm', { action: 'resume', id: j.id })
  assert.equal(resume.paused, null)
  await f.run('第一件验收完成', 'todo', { action: 'done', id: x.id })
  const done = await f.run('北岸验收通过', 'task', { action: 'done', id: a.id })
  assert.deepEqual(done.stoppedAlarms, [j.id])
  const view = f.view().overview
  assert.equal(view.alarms.count, 1)
  assert.equal(view.alarms.items[0].id, k.id)
  assert.equal(view.todos.items[0].id, y.id)
  assert.equal(view.tasks.items[0].id, b.id)
})
test('one shot task query survives crash after claim without exposing other goal context', async (t) => {
  const f = fixture(t)
  const a = await f.run('登记北岸', 'task', { action: 'add', body: '北岸' })
  const b = await f.run('另外记录南城', 'task', { action: 'add', body: '南城' })
  await f.run('给北岸记单测', 'todo', { action: 'add', target: a.id, body: '单测' })
  await f.run('给南城记验收', 'todo', { action: 'add', target: b.id, body: '验收' })
  const job = await f.run('过十分钟查看南城', 'alarm', {
    action: 'add',
    taskId: b.id,
    mode: 'query',
    body: '查看进展',
    afterMinutes: '10',
  })
  f.bot.enqueue = async () => {}
  f.bot.events.tick(job.due)
  assert.equal(f.view().overview.alarms.count, 0)
  f.state.calls = [
    act('todo', { action: 'list' }, 'list'),
    act('todo', { action: 'list', target: a.id }, 'other'),
  ]
  await f.restart()
  const first = f.state.requests.at(-2)
  assert.equal(tail(first).history.focus.id, b.id)
  const fired = f.view().messages.find((m) => m.kind === 'timer')
  assert.equal(fired.operations[0].status, 'completed')
  assert.equal(fired.operations[1].status, 'failed')
  assert.ok(!f.bot.harness.sessions.read(f.a).some((m) => JSON.stringify(m).includes('定时查询 E1')))
  assert.ok(!JSON.stringify(first.messages).includes('北岸'))
  assert.deepEqual(
    f.state.answers[0].items.map((t) => t.body),
    ['验收'],
  )
  assert.ok(f.state.answers[1].error)
  assert.equal(f.bot.engine.sql('SELECT count(*) n FROM alarm_inputs').get().n, 0)
  assert.equal(f.view().messages.filter((m) => m.kind === 'timer').length, 1)
})
test('unparseable or denied local mutation decisions cannot modify tasks', async (t) => {
  const f = fixture(t)
  for (const verdict of ['DENY', 'ALLOW because', 'maybe']) {
    f.state.verdict = verdict
    const result = await f.run('讨论任务', 'task', { action: 'add', body: '不应建立' })
    assert.ok(result.error)
  }
  assert.equal(f.view().overview.tasks.count, 0)
})
test('paused timers do not fire, rescheduling keeps identity and resumes exactly once', async (t) => {
  const f = fixture(t)
  const g = await f.run('登记验收', 'task', { action: 'add', body: '验收' })
  const a = await f.run('稍后提醒我检查验收', 'alarm', {
    action: 'add',
    body: '核查',
    taskId: g.id,
    afterMinutes: '5',
  })
  await f.run('暂停这个提醒', 'alarm', { action: 'pause', id: a.id })
  await f.restart()
  f.bot.events.tick(a.due + 1)
  assert.equal(f.view().messages.filter((m) => m.kind === 'timer').length, 0)
  assert.equal(f.view().threads.find((t) => t.id === f.a).next_alarm, null)
  const b = await f.run('挪到十五分钟后', 'alarm', { action: 'reschedule', id: a.id, afterMinutes: '15' })
  assert.equal(a.id, b.id)
  assert.equal(b.taskId, g.id)
  await f.run('恢复一下', 'alarm', { action: 'resume', id: b.id })
  f.bot.events.tick(b.due)
  f.bot.events.tick(b.due + 1)
  const fired = f.view().messages.filter((m) => m.kind === 'timer')
  assert.equal(fired.length, 1)
  assert.match(fired[0].reply, /G1 · 验收 · 核查/)
})

test('periodic completion script is silent across restarts and deduplicates list and feed on recovery', async (t) => {
  const f = fixture(t)
  let status = 'in_progress',
    broken = false
  const attach = () => {
    f.bot.engine.api.activityCatalogue = async () => ({
      partial: broken,
      sessions: [
        { ref, status, cwd: '/repo/one' },
        { ref: other, cwd: '/repox', status },
      ],
    })
  }
  attach()
  const args = { action: 'add', body: '完成通知', mode: 'completions', everyMinutes: '5', workspace: '/repo' }
  const a = await f.run('每五分钟查一下这个目录有无新完成', 'alarm', args)
  assert.equal(a.id, 'E1')
  assert.equal((await f.run('同样的检查', 'alarm', args)).existing, true)
  const fire = async (due) => {
    f.bot.events.tick(due)
    f.bot.events.tick(due)
    await Promise.all(f.bot.events.monitors.running.values())
  }
  const notifications = () => f.view().messages.filter((m) => m.kind === 'timer')
  await fire(a.due)
  assert.equal(notifications().length, 0)
  await f.restart()
  attach()
  broken = true
  status = 'completed'
  f.state.items = [
    { id: 2, session: ref, turn_id: 't1', status },
    { id: 3, session: other, turn_id: 't2', status },
  ]
  await fire(a.due + 300000)
  assert.equal(f.view().overview.alarms.items[0].failed, true)
  await fire(a.due + 600000)
  assert.equal(notifications().length, 1)
  broken = false
  await fire(a.due + 900000)
  assert.deepEqual(notifications().at(-1).sources, [{ ref, title: ref }])
  await fire(a.due + 1200000)
  assert.equal(notifications().length, 2)
  assert.equal(f.view().overview.alarms.items[0].failed, false)
  assert.equal((await f.run('取消', 'alarm', { action: 'cancel', id: 'E1' })).cancelled, 'E1')
  assert.equal(f.bot.engine.sql('select count(*) n from alarm_monitors').get().n, 0)
})
test('GitHub watcher handles same-second close, reopen, PR exclusion and repo scope', async () => {
  const { issues } = await import('../src/issue-monitor.js')
  let items = []
  const read = async () => async (q) => {
    assert.ok(q.includes('author:@me') && q.includes('repo:a/b'))
    return { items, total_count: items.length }
  }
  const scan = (prev, ms) => issues('a', prev, 'a/b', ms, read)
  const closed = {
    id: 10,
    closed_at: new Date(3000).toISOString(),
    title: 'update',
    html_url: 'https://github.com/a/b/issues/1',
    state: 'closed',
    state_reason: 'completed',
  }
  items = [closed]
  const initial = await scan(null, 3000)
  assert.equal(initial.answer, undefined)
  items.push({ ...closed, id: 11 }, { ...closed, id: 12, pull_request: {} })
  const first = await scan(initial.state, 5000)
  assert.match(first.answer.reply, /1 项关闭/)
  assert.equal((await scan(first.state, 6000)).answer, undefined)
  items = [{ ...closed, closed_at: new Date(7000).toISOString() }]
  assert.ok((await scan(first.state, 8000)).answer)
})
test('search keeps user words after option terminator, with fixed binary and scope', async () => {
  const { cliSkill } = await import('../skills/oneagent/cli.js')
  const skill = cliSkill(
    '/bin/example',
    async (binary, args, opts) => {
      assert.deepEqual(args, [
        'fleet',
        'search',
        '--project=p',
        '--related=issues/',
        '--json',
        '--',
        '--config=/x',
      ])
      assert.equal(opts.env.ONEAGENT_FLEET_SCOPE, 'scope')
      assert.equal(opts.shell, false)
      return { stdout: '{"sessions":[]}' }
    },
    'scope',
  )
  await skill.searchMessages({ query: '--config=/x', project: 'p', related: 'issues/' })
})

test('silent system approvals, visible human review even when the title matches', async () => {
  const { completions } = await import('../skills/oneagent/completion-monitor.js')
  const prompts = [
    {
      type: 'user',
      text: 'The following is the Codex agent history whose request action you are assessing. example',
    },
  ]
  const api = {
    activityCatalogue: async () => ({ sessions: [{ ref, status: 'completed', title: 'Guardian review' }] }),
    transcript: async () => ({ ref, messages: prompts }),
    completions: async () => ({ items: [], next: 1 }),
  }
  const before = { cursor: 1, open: [ref] }
  assert.equal((await completions(api, before)).answer, undefined)
  prompts.push({ type: 'user', text: 'please review the concurrency change' })
  assert.equal((await completions(api, before)).answer.sources[0].ref, ref)
})

test('completion-only watch keeps its W id, filters blockers, failures and duplicate turns across restart', async (t) => {
  const f = fixture(t)
  const set = (notify) => f.run('调整提醒范围', 'watch', { action: 'add', refs: ref, notify })
  await set('progress')
  const result = (await set('completed')).watches[0]
  assert.equal(result.watch, 'W1')
  assert.equal(result.notify, 'completed')
  assert.equal(result.progress, false)
  await f.restart()
  assert.equal(f.view().overview.watches.items[0].detail, '仅成功完成')
  const obs = f.bot.observer
  assert.equal(obs.watches(f.a)[0].notify, 'completed')
  const row = f.bot.db.prepare('select * from watches where id=1').get()
  for (const status of ['input_required', 'failed']) obs.observe(row, { turn_id: 't1', status })
  const notices = () => f.view().messages.filter((m) => m.kind === 'watch')
  await f.bot.events.sync()
  assert.equal(notices().length, 0)
  f.state.items = ['failed', 'cancelled', 'incomplete', 'completed', 'completed'].map((status, i) => ({
    id: i + 2,
    turn_id: 't' + (i + 1),
    session: ref,
    status,
  }))
  await f.bot.events.sync()
  await f.restart()
  await f.bot.events.sync()
  assert.equal(notices().length, 2)
  assert.deepEqual(
    notices().map((m) => m.sources[0].turn_id),
    ['t4', 't5'],
  )
  assert.equal((await set('results')).watches[0].notify, 'results')
})

test('assistant identities keep roles, memory files and reminders across rename and restart', async (t) => {
  const f = fixture(t)
  const read = (thread, file = 'agent.md') => f.bot.profiles.read(thread, file)
  const orig = read(f.a)
  const r = await f.run('把你的角色改成发布巡检员', 'profile', {
    action: 'update',
    file: orig.file,
    version: orig.version,
    body: '发布巡检员',
  })
  assert.equal(r.saved, true)
  assert.equal(read(f.a).body, '发布巡检员')
  assert.notEqual(read(f.b).body, '发布巡检员')
  assert.throws(() => f.bot.profiles.save(f.a, { ...orig, body: 'stale' }))
  assert.throws(() => read(f.a, '../agent.md'))
  const p = read(f.a, 'memory.md')
  f.bot.profiles.save(f.a, { ...p, body: '只关注北区' })
  await f.restart()
  assert.equal(f.view().overview.memories.items[0].label, '只关注北区')
  assert.deepEqual(f.view(f.b).overview.memories, { count: 0, items: [] })
  await f.ask('介绍一下自己', [])
  assert.ok(JSON.stringify(f.state.requests.at(-1)).includes('发布巡检员'))
  await f.ask('介绍一下自己', [], f.b)
  assert.ok(!JSON.stringify(f.state.requests.at(-1)).includes('发布巡检员'))
})
