// Offline smoke test for the actual macOS helper, embedded bundle and CLI.
// Usage: node test-assistant.mjs /path/to/oneAgent.app
import assert from 'node:assert/strict'
import { promisify } from 'node:util'
import { execFile, spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { createServer, request } from 'node:http'
import { createHash, randomUUID } from 'node:crypto'
import { resolve, join } from 'node:path'
import { setTimeout as sleep } from 'node:timers/promises'

const helper = resolve(process.argv[2], 'Contents/Resources/bin/oneagent-assistant')
const home = await mkdtemp('/private/tmp/oa-')
const token = randomUUID()
// --cycles uses a private HOME and a fake gateway. No real sessions or model.
const cycles = process.argv.includes('--cycles')
const main = 'smoke-machine:codex:demo'
const worker = 'smoke-machine:codex:worker'
const session = { machine: 'smoke-machine', engine: 'codex', native_id: 'demo', cwd: '/repo', title: 'Main' }
const feed = []
let offline = false
let history
function complete(ref, turn_id) {
  feed.push({ id: feed.length + 13, session: ref, turn_id, status: 'completed' })
}
const gateway = createServer((req, res) => {
  if (req.headers.authorization !== 'Bearer ' + token || req.method !== 'GET') {
    res.writeHead(403).end()
    return
  }
  res.setHeader('Content-Type', 'application/json')
  if (cycles) {
    const path = new URL(req.url, 'http://localhost')
    if (offline) return res.writeHead(503).end()
    if (path.pathname === '/v1/notifications/completions') {
      const after = Number(path.searchParams.get('after'))
      return res.end(JSON.stringify({ items: after ? feed.filter(e => e.id > after) : [], next: 12 + feed.length }))
    }
    if (path.pathname === '/v1/sessions') {
      return res.end(JSON.stringify({ sessions: [session, { ...session, title: 'Worker', native_id: 'worker', parent_thread_id: 'demo' }] }))
    }
    if (decodeURIComponent(path.pathname) === '/v1/sessions/' + main) return res.end(JSON.stringify(session))
    if (path.pathname.endsWith('/events')) {
      const events = feed.map(e => ({ turn_id: e.turn_id, type: 'assistant', ts: new Date(), text: e.turn_id }))
      if (history) events.push(history)
      return res.end(JSON.stringify({ events }))
    }
  }
  if (req.url === '/v1/notifications/completions?after=0&limit=100')
     return res.end(JSON.stringify({ items: [], next: 12 }))
   if (req.url === '/v1/sessions/smoke-machine:codex:demo/messages/smoke_1234567890')
     return res.end(JSON.stringify({ state: 'pending' }))
   if (req.url !== '/v1/machines') return res.writeHead(404).end()
   res.end(JSON.stringify([{ machine: 'smoke-machine', last_seen: new Date(), online: true }]))
})
gateway.listen(0, '127.0.0.1')
await once(gateway, 'listening')
const url = 'http://127.0.0.1:' + gateway.address().port
const scope = createHash('sha256')
  .update(url + '\0' + token)
  .digest('hex')
  .slice(0, 24)
const socketPath = join(home, '.local/state/oneagent-assistant', scope, 'run/bot.sock')
let child
function call(body) {
  return new Promise((resolve, reject) => {
    const req = request(
      {
        method: 'POST',
        socketPath,
        path: '/assistant',
        headers: { 'Content-Type': 'application/json', 'X-Assistant-Owner': 'desktop' },
      },
      (res) => {
        let data = ''
        res.setEncoding('utf8')
        res.on('data', (chunk) => {
          data += chunk
        })
        res.on('end', () => {
          try {
            assert.equal(res.statusCode, 200, data)
            resolve(JSON.parse(data))
          } catch (error) {
            reject(error)
          }
        })
      },
    )
    req.on('error', reject)
    req.setTimeout(5000, () => req.destroy(new Error('socket timeout')))
    req.end(JSON.stringify(body))
  })
}
async function start() {
  child = spawn(helper, [], { env: { HOME: home, PATH: process.env.PATH }, cwd: home, stdio: 'inherit' })
  for (let i = 0; i < 100; i++) {
    assert.equal(child.exitCode, null, 'assistant helper exited')
    try {
      return await call({ op: 'settings' })
    } catch (e) {
      if (!['ENOENT', 'ECONNREFUSED'].includes(e.code)) throw e
    }
    await sleep(80)
  }
  throw Error('assistant never became ready')
}
async function stop() {
  if (child && child.exitCode === null && child.signalCode === null) {
    const exit = once(child, 'exit')
    child.kill('SIGTERM')
    await exit
  }
}
try {
  const dir = join(home, '.config/oneagent')
  await mkdir(dir, { recursive: true })
  await writeFile(
    join(dir, 'config.toml'),
    '[remote]\nenabled = true\nurl = "' + url + '"\ntoken = "' + token + '"\n',
  )
  async function fleet(...args) {
     const { stdout } = await promisify(execFile)(resolve(helper, '../oneagent'), ['fleet', ...args, '--json'],
       { env: { HOME: home, PATH: '/usr/bin:/bin' }, timeout: 10000 })
     return JSON.parse(stdout)
   }
   assert.deepEqual(await fleet('completions'), { items: [], next: 12 })
   assert.equal((await fleet('receipt', 'smoke-machine:codex:demo', '--request-id', 'smoke_1234567890')).receipt.state, 'pending')
   const { settings } = await start()
  assert.equal(settings.key_set, false)
  await call({ op: 'save', config: { ...settings, enabled: true } })
  const { thread_id, threads } = await call({ op: 'create', id: randomUUID() })
  assert.equal(threads[0].active_runs, 0)
  assert.equal(threads[0].waiting_runs, 0)
  async function ask(text, pattern, id = randomUUID()) {
    let page = await call({ op: 'send', thread_id, text, id })
    for (let i = 0; i < 100; i++) {
      const message = page.messages.find((m) => m.id === id)
      assert.equal(message.kind, 'user')
      if (!message.pending) {
        assert.equal(message.status, 'completed', message.reply)
        assert.match(message.reply, pattern)
        return
      }
      assert.ok(['queued', 'running'].includes(message.status) && message.stage)
      await sleep(60)
      page = await call({ op: 'open', thread_id })
    }
    throw Error('missing reply for ' + text)
  }
  await ask('/skills', /CLI 已挂载/)
  await ask('/skill oneagent', /oneAgent/)
  await ask('/machines', /smoke-machine/)
  await ask('/runs', /分身/)
  await ask('/tasks', /任务/)
  await ask('/events', /订阅/)
  await ask('/todo session 验证状态栏', /验证状态栏/)
   const peek = await call({ op: 'open', thread_id })
   assert.equal(peek.overview.todos.count, 1)
   assert.match(peek.overview.todos.items[0].label, /验证状态栏/)
   const other = await call({ op: 'create', id: randomUUID(), text:'巡检助理',avatar:35,profile:{file:'agent.md',body:'核对发布结论'} })
   assert.equal(other.threads.find(t=>t.id===other.thread_id).avatar,35)
   assert.equal((await call({op:'profile',thread_id:other.thread_id,profile:{file:'agent.md'}})).profile.body,'核对发布结论')
   const baseline=(await call({op:'notifications'})).alerts
   assert.equal(baseline.items.length,0)
   assert.equal(other.threads.find(t=>t.id===other.thread_id).title,'巡检助理')
   const profile = async (file,thread_id) => (await call({op:'profile', thread_id,profile:{file}})).profile
   for(const file of ['agent.md','memory.md']){
     const current = await profile(file,other.thread_id)
     await call({op:'save_profile',thread_id:other.thread_id,profile:{...current,body:'巡检专用'+file}})
     assert.notEqual((await profile(file,thread_id)).body,'巡检专用'+file)
   }
   await call({op:'rename',thread_id:other.thread_id,text:'新名称'})
   assert.equal((await call({ op: 'open', thread_id: other.thread_id })).overview.todos.count, 0)
   const id = randomUUID()
  await ask('/workspace /tmp/smoke', /smoke/, id)
  await stop()
  await start()
  await ask('/workspace /tmp/smoke', /smoke/, id)
  await ask('/workspace', /smoke/)
  const page = await call({ op: 'open', thread_id })
  assert.equal(page.overview.todos.count, 1)
  for(const file of ['agent.md','memory.md'])assert.equal((await profile(file,other.thread_id)).body,'巡检专用'+file)
  assert.equal((await call({op:'open',thread_id:other.thread_id})).overview.memories.count,1)
  assert.equal(page.messages.filter((m) => m.id === id).length, 1)
  if (cycles) {
    await ask('/watch ' + main, /W1/)
    await stop()
    // Accelerate only this fixture. The public tool's five-minute minimum is unchanged.
    const { DatabaseSync } = await import('node:sqlite')
    const db = new DatabaseSync(resolve(socketPath, '../../data/assistant/threads.sqlite'))
    const insert = db.prepare('INSERT INTO assistant_jobs(thread,due,period,prompt) VALUES(?,?,5000,?)')
    const add = (mode) => {
      const { lastInsertRowid } = insert.run(thread_id, Date.now(), mode)
      db.prepare('INSERT INTO assistant_job_options(job,mode) VALUES(?,?)').run(lastInsertRowid, mode)
      return lastInsertRowid
    }
    add('reminder')
    const job = add('completions')
    db.prepare('INSERT INTO alarm_monitors VALUES(?,?,?,?,0)').run(
      job, '', JSON.stringify({ cursor: 12, open: [main] }), Date.now(),
    )
    db.close()
    const count = (page, kind) => page.messages.filter(m => m.kind === kind).length
    async function observe(label, ready, timeout = 35000) {
      const end = Date.now() + timeout
      let p
      do {
        p = await call({ op: 'open', thread_id })
        assert.equal(p.overview.watches.count, 1)
        assert.equal(p.overview.alarms.count, 2)
        if (ready(p)) {
          console.log(label, 'timer messages', count(p, 'timer'), 'watch messages', count(p, 'watch'))
          return p
        }
        await sleep(300)
      } while (Date.now() < end)
      throw Error('timeout ' + label + JSON.stringify(p.overview))
    }
    const notices = p => p.messages.filter(m => m.kind === 'timer' && m.sources?.length)
    const monitor = p => p.overview.alarms.items.find(i => i.id === 'E' + job)
    complete(worker, 'sub')
    complete(main, 'first')
    session.status = 'completed'
    await start()
    await observe('initial completion', p => count(p, 'watch') === 1 && notices(p).length === 1)
    offline = true
    complete(main, 'second')
    const failed = await observe('gateway offline', p => monitor(p).failed && p.overview.watches.items[0]?.failed)
    offline = false
    await observe('automatic recovery', p => !monitor(p).failed && count(p, 'watch') === 2 && notices(p).length === 2)
    await stop()
    complete(main, 'third')
    await start()
    const recovered = await observe('restart', p => count(p, 'watch') === 3 && notices(p).length === 3)
    const quiet = await observe('quiet cycle', p => monitor(p).checked > monitor(recovered).checked)
    assert.equal(count(quiet, 'watch'), 3)
    assert.equal(notices(quiet).length, 3)
    assert.ok(count(quiet, 'timer') > count(failed, 'timer'))
    for (const msg of notices(quiet)) assert.deepEqual(msg.sources.map(s => s.ref), [main])
    session.state = 'open'
    session.updated_at = new Date()
    history = { turn_id: 'history_msg_native', type: 'assistant', text: 'intermediate', ts: new Date() }
    const open = await observe('native commentary', p => monitor(p).checked > monitor(quiet).checked)
    assert.equal(notices(open).length, 3)
    assert.equal(count(open, 'watch'), 3)
    session.state = 'done'
    session.updated_at = new Date()
    history = { ...history, text: 'final', ts: new Date() }
    await observe('native done', p => count(p, 'watch') === 4 && notices(p).length === 4)
    const pageAlerts=(await call({op:'notifications',after:baseline.next,scope:baseline.scope})).alerts
    assert.ok(pageAlerts.items.some(n=>n.thread===thread_id&&n.kind==='alarm'))
    assert.ok(pageAlerts.items.some(n=>n.thread===thread_id&&n.kind==='report'))
    assert.equal((await call({op:'notifications',after:pageAlerts.next,scope:baseline.scope})).alerts.items.some(n=>n.id<=pageAlerts.next),false)
    console.log('PASS recurring reminders, watch, outage, catch-up, restart, quiet cycles, child exclusion')
  }
  console.log('PASS helper, socket, bundled skill, CLI, snapshots, restart and idempotent send')
} finally {
  await stop()
  gateway.close()
  await rm(home, { recursive: true, force: true })
}
