import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, readdirSync, writeFileSync } from 'node:fs'
import { join, dirname } from 'node:path'
import { tmpdir } from 'node:os'
import { spawnSync } from 'node:child_process'
import { DatabaseSync } from 'node:sqlite'
import { Bot } from '../src/bot.js'
import { makeGateway } from '../src/gateway.js'
import { databasePath } from '../src/storage.js'

const t = { machine: 'dev:1', engine: 'codex', cwd: '/repo' }
const ref = 'dev:1:codex:n'
const managed = 'a'.repeat(24)
const token = 'test-token'
const url = 'http://localhost'
const path = () => join(mkdtempSync(join(tmpdir(), 'p0-')), 'bot.sqlite')
const post = (bot, text, id = crypto.randomUUID(), thread = 'dm', replyTo) =>
  bot.post({ id, thread, text, replyTo })

function setup(dbPath = path()) {
  const f = { dbPath, writes: [], reads: [], events: [], next: 1 }
  f.start = (options = {}) => {
    const api = makeGateway({ url, token, targets: { repo: t }, ...options,
      async http(url, init) {
        const u = new URL(url)
        if (init.method === 'POST') {
          f.writes.push(JSON.parse(init.body))
          if (f.reject) return new Response('', { status: 403 })
          if (f.lost) throw Error('response lost')
          return Response.json({ result: { id: managed, native_id: 'n', turn_id: 'turn' + f.writes.length } })
        }
        f.reads.push(u.pathname + u.search)
        if (u.pathname.endsWith('/completions')) {
          const after = Number(u.searchParams.get('after'))
          return Response.json({ items: after ? f.events.filter(e => e.id > after) : [], next: f.next })
        }
        if (u.pathname.includes('/run-receipts/') || u.pathname.includes('/messages/'))
          return Response.json(f.lookup || { state: 'pending' })
        if (u.pathname.endsWith('/sessions')) return Response.json({ sessions: [] })
        return Response.json({ ...t, managed_id: managed, native_id: 'n', status: 'completed' })
      }
    })
    f.bot = new Bot({ dbPath, control: options.control !== false, api })
    f.say = (...args) => post(f.bot, ...args)
    return f.bot
  }
  f.finish = (turn, status = 'completed', session = ref) =>
    f.events.push({ id: ++f.next, session, turn_id: turn, status })
  f.start()
  return f
}

test('独占锁、消息引用、同目录冲突、队列逆序完成、验收、失败单重试', async () => {
  const f = setup()
  assert.throws(() => setup(f.dbPath), /locked/)
  await f.bot.recover()
  const one = await f.say('/run repo run', 'orig')
  await f.say(one.confirm, 'ack')
  const busy = await f.say('/run repo busy', undefined, 'other')
  assert.match((await f.say(busy.confirm, undefined, 'other')).error, /在途/)
  assert.ok((await f.say('/task T1', undefined, 'other')).error)
  assert.ok((await f.say('/task', undefined, 'other', 'ack')).error)
  assert.equal((await f.say('进度呢？', 'ask', 'dm', 'orig')).ticket, 'T1')
  assert.throws(() => f.say('进度呢？', 'ask', 'dm', 'ack'), /不一致/)
  const two = await f.say('/send T1 follow up', 'follow', 'dm', 'ack')
  assert.equal(two.ticket, 'T3')
  assert.ok((await f.say('/task T3', undefined, 'dm', 'orig')).error)
  await f.say(two.confirm)
  assert.equal((await f.say('/task T3')).parent, 'T1')
  assert.ok((await f.say('/accept T1')).error)
  f.finish('turn2', 'failed')
  await f.bot.poll()
  assert.equal((await f.say('/task T1')).state, 'accepted')
  assert.equal((await f.say('/task T3')).stage, 'blocked')
  f.finish('turn1')
  await Promise.all([f.bot.poll(), f.bot.poll()])
  assert.equal((await f.say('/task T1')).stage, 'checking')
  assert.equal((await f.say('/accept T1')).goalState, 'completed')
  assert.ok((await f.say('/retry T1')).error)
  const retry = await f.say('/retry T3')
  assert.equal(retry.attempt, 2)
  const sent = await f.say(retry.confirm)
  assert.notEqual(sent.request, f.writes[1].request_id)
  f.finish('turn2')
  await f.bot.poll()
  const task = await f.say('/task T3')
  assert.equal(task.state, 'accepted')
  assert.equal(task.history.filter(h => h.state === 'failed').length, 1)
  assert.equal(f.bot.notifications().length, 2)
  assert.equal((await f.say('/revoke T2', undefined, 'other')).state, 'revoked')
  assert.ok((await f.say(busy.confirm, undefined, 'other')).error)
  f.bot.db.close()
})

for (const action of ['/run repo check', '/send ' + ref + ' check']) {
  test(action + ' 超时后仅查原请求，晚到回执关联先到事件，通知游标重启不丢', async () => {
    const f = setup()
    await f.bot.recover()
    f.lost = true
    const plan = await f.say(action)
    const result = await f.say(plan.confirm, 'confirm')
    assert.equal(result.state, 'unknown')
    f.finish('fast')
    await f.bot.poll()
    assert.ok((await f.say('/retry T1')).error)
    f.bot.db.close()
    f.start({ token: 'rotated' })
    const offset = f.reads.length
    await f.bot.recover()
    assert.equal(f.reads.slice(offset).some(path => path.includes(result.request)), false)
    assert.equal((await f.say('/task T1')).state, 'unknown')
    f.bot.db.close()
    f.start()
    f.lookup = { state: 'accepted', result: { turn_id: 'fast', native_id: 'n' } }
    await f.bot.recover()
    const expected = action.startsWith('/run') ? '/v1/run-receipts/' + result.request + '?machine=dev%3A1&engine=codex'
      : '/v1/sessions/' + encodeURIComponent(ref) + '/messages/' + result.request
    assert.ok(f.reads.includes(expected))
    assert.equal((await f.say('/task T1')).stage, 'checking')
    assert.deepEqual(await f.say(plan.confirm, 'confirm'), result)
    assert.equal(f.writes.length, 1)
    assert.deepEqual(f.bot.notifications(1).map(x => x.state), ['completed'])
    f.bot.db.close()
    await f.start().recover()
    assert.equal(f.bot.notifications().length, 2)
    assert.equal(f.writes.length, 1)
    f.bot.db.close()
  })
}

function crash(where) {
  const dbPath = path()
  const src = `
    import { Bot } from '${new URL('../src/bot.js', import.meta.url)}'
    import { makeGateway } from '${new URL('../src/gateway.js', import.meta.url)}'
    const api = makeGateway({ url:'http://localhost',token:'test-token',targets:{repo:${JSON.stringify(t)}},
      http: async () => process.exit(73) })
    const bot = new Bot({ api, control:true, dbPath:${JSON.stringify(dbPath)} })
    if ('${where}' === 'ready') bot.engine.execute = () => process.exit(73)
    if ('${where}' === 'inbox') bot.handle = () => process.exit(73)
    const x = await bot.post({ id:'preview',thread:'dm',text:'/run repo test' })
    await bot.post({ id:'yes',thread:'dm',text:x.confirm })
  `
  const r = spawnSync(process.execPath, ['--input-type=module', '-e', src], { encoding: 'utf8' })
  assert.equal(r.status, 73, r.stderr)
  return setup(dbPath)
}

test('子进程中断在入箱、已批准未发、提交后无回执三个位置', async () => {
  for (const point of ['inbox', 'ready', 'sending']) {
    const f = crash(point)
    await f.bot.recover()
    const state = { inbox: 'pending', ready: 'accepted', sending: 'unknown' }[point]
    const task = await f.say('/task T1')
    assert.equal(task.state, state)
    const preview = await f.say('/run repo test', 'preview')
    assert.equal(preview.ticket, 'T1')
    if (point !== 'inbox') assert.equal((await f.say(preview.confirm, 'yes')).state, state)
    assert.equal(f.writes.length, point === 'ready' ? 1 : 0)
    if (point === 'ready') assert.equal(f.writes[0].request_id, task.request)
    f.bot.db.close()
  }
})

test('已批准命令重启时再校验期限、控制权、凭据与目标路径', async () => {
  for (const opt of [{ control: false }, { token: 'rotated' }, { targets: { repo: { ...t, cwd: '/else' } } }, {}]) {
    const f = crash('ready')
    if (!Object.keys(opt).length) f.bot.db.exec('UPDATE tasks SET expires=1')
    f.bot.db.close()
    await f.start(opt).recover()
    assert.equal(f.writes.length, 0)
    assert.ok(['revoked', 'expired'].includes((await f.say('/task T1')).state))
    f.bot.db.close()
  }
})

test('监听基线、精确一次、重复别名、取消与跨线程隔离', async () => {
  const f = setup()
  await f.bot.recover()
  f.finish('before')
  const w = await f.say('/watch ' + ref)
  assert.equal((await f.say('/watch ' + ref)).watch, w.watch)
  await f.say('/watch ' + ref + ' specific', undefined, 'b')
  assert.ok((await f.say('/unwatch ' + w.watch, undefined, 'b')).error)
  f.bot.db.close()
  f.finish('first')
  f.finish('specific', 'failed', 'dev:1:codex:~oneagent-' + managed)
  f.finish('specific', 'failed')
  await f.start().recover()
  assert.deepEqual(f.bot.notifications().map(n => n.thread + n.turn).sort(),
    ['bspecific','dmfirst','dmspecific'])
  assert.equal((await f.say('/watches', undefined, 'b')).watches.length, 0)
  assert.equal((await f.say('/unwatch ' + w.watch)).stopped, 'W1')
  f.finish('last')
  await f.bot.poll()
  assert.equal(f.bot.notifications().length, 3)
  f.bot.db.close()
})

test('本机快照在 Gateway 完成流不可用时仍可核对取消', async () => {
  const f = setup()
  const binary = join(dirname(f.dbPath), 'fake-oneagent')
  writeFileSync(binary, `#!/bin/sh
[ "$1 $2 $3 $4 $5 $6 $7" = "session watch --snapshot --turn turn1 --json ${managed}" ] || exit 2
echo '{"target":"${managed}","turn_id":"turn1","status":"cancelled","native_id":"n"}'
`, { mode: 0o700 })
  f.bot.db.close()
  f.start({ localMachine: t.machine, binary })
  await f.say((await f.say('/run repo check')).confirm)
  f.bot.engine.api.completions = async () => { throw Error('offline') }
  const watch = await f.say('/watch ' + ref + ' turn1', undefined, 'watcher')
  assert.equal(watch.watch, 'W1')
  await assert.rejects(f.bot.poll(), /offline/)
  assert.equal(f.bot.notifications().find(x => x.thread === 'watcher').state, 'cancelled')
  assert.equal((await f.say('/task T1')).state, 'cancelled')
  f.bot.db.close()
})

test('v0 备份与原地迁移，旧确认撤销，已发送冻结，历史轮次仍需验收', async () => {
  const file = path()
  const old = new DatabaseSync(file)
  old.exec(`CREATE TABLE tasks(code TEXT PRIMARY KEY, thread TEXT, plan TEXT, expires INTEGER,
    request TEXT UNIQUE, state TEXT, receipt TEXT);
    CREATE TABLE inbox(id TEXT PRIMARY KEY,thread TEXT,text TEXT,answer TEXT);
    INSERT INTO inbox VALUES('old','dm','/help','{"old":true}');`)
  for (const state of ['pending','sending','completed']) {
    old.prepare("INSERT INTO tasks VALUES(?,'dm',?,9999999999999,?,?,NULL)")
      .run(state, JSON.stringify({ ...t, target: 'repo' }), state, state)
  }
  old.close()
  const f = setup(file)
  await f.bot.recover()
  assert.equal((await f.say('/task T1')).state, 'revoked')
  assert.equal((await f.say('/task T2')).state, 'unknown')
  assert.equal((await f.say('/task T3')).stage, 'checking')
  assert.deepEqual(await f.say('/help', 'old'), { old: true })
  assert.ok(readdirSync(dirname(file)).some(x => x.includes('.pre-p0-')))
  assert.equal(f.writes.length, 0)
  f.bot.db.close()
  const dir = dirname(path())
  const api = f.bot.engine.api
  assert.equal(databasePath(dir, api, {}), databasePath(dir, { ...api, targets: [] }, {}))
  assert.throws(() => new Bot({ dbPath: file, api, owner: 'different' }), /BOT_OWNER/)
})

test('事务中断时游标与投递一同回滚，派单与同对话订阅合并通知', async () => {
  const f = setup()
  await f.bot.recover()
  await f.say('/watch ' + ref)
  await f.say((await f.say('/run repo check')).confirm)
  f.finish('turn1')
  f.bot.db.exec("CREATE TRIGGER crash BEFORE INSERT ON feed BEGIN SELECT RAISE(ABORT,'interrupted'); END")
  await assert.rejects(f.bot.poll(), /interrupted/)
  assert.equal(f.bot.observer.cursor(), 1)
  assert.equal((await f.say('/task T1')).state, 'accepted')
  f.bot.db.exec('DROP TRIGGER crash')
  f.bot.db.close()
  await f.start().recover()
  assert.equal(f.bot.observer.cursor(), 2)
  assert.equal(f.bot.notifications().length, 1)
  assert.equal((await f.say('/task T1')).stage, 'checking')
  f.bot.db.close()
})

test('拒绝回执允许重新预览，无法确认的 5xx 保持冻结', async () => {
  const f = setup()
  f.reject = true
  const sent = await f.say((await f.say('/run repo check')).confirm)
  assert.equal(sent.state, 'rejected')
  const retry = await f.say('/retry T1')
  f.bot.engine.api.dispatch = async () => { throw Error('Gateway HTTP 502') }
  assert.equal((await f.say(retry.confirm)).state, 'unknown')
  assert.ok((await f.say('/retry T1')).error)
  f.lookup = { state: 'rejected' }
  await f.say('/sync')
  assert.equal((await f.say('/task T1')).state, 'rejected')
  f.bot.db.close()
})

test('会话最新的回复不作为较早任务的交付', async () => {
  const f = setup()
  await f.say((await f.say('/run repo check')).confirm)
  const api = makeGateway({ url, token, targets: { repo: t }, http: async url =>
    Response.json(url.includes('/events') ? { events: [
      { type: 'assistant', turn_id: 'turn1', text: 'old' }, { type: 'assistant', turn_id: 'turn2', text: 'new' }
    ] } : { ...t, native_id: 'n' }) })
  f.bot.engine.api.read = api.read
  assert.deepEqual((await f.say('/read T1')).messages.map(m => m.text), ['old'])
  f.bot.db.close()
})
