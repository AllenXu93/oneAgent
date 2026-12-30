import test from 'node:test'
import assert from 'node:assert/strict'
import { DatabaseSync } from 'node:sqlite'
import { Bot } from '../src/bot.js'
import { Harness } from '../src/harness/index.js'
import { simulated, tail, call } from '../integration/pi-fixture.js'

const post = (bot, text, thread = 'one') => bot.post({ id: crypto.randomUUID(), thread, text })
const finish = (summary) => [call('agent_finish', { summary, evidence: 'path:42', todos: 'check' })]
const tick = () => new Promise((resolve) => setImmediate(resolve))
async function until(fn) {
  for (let i = 0; i < 200; i++) {
    if (fn()) return
    await new Promise((resolve) => setTimeout(resolve, 5))
  }
  assert.fail('condition timed out')
}
test('Pi parent forks paired steps, waits for a question, replies and collects once', async () => {
  let main = 0,
    child = 0
  const requests = []
  const bot = new Bot({
    api: { endpoint: 'test' },
    adapters: [],
    model: simulated((req) => {
      requests.push(req)
      if (tail(req).actor !== 'main') {
        if (++child === 1)
          return [call('agent_send', { target: 'parent', kind: 'question', body: 'which branch?' })]
        return finish('reviewed main')
      }
      switch (++main) {
        case 1:
          return [call('task_status')]
        case 2:
          return [call('agent_start', { goal: 'review', context: 'fork' })]
        case 3:
          return [call('run_wait', { runIds: 'R1', until: 'any', timeoutMs: '500' })]
        case 4:
          return [call('agent_send', { target: 'A1', kind: 'answer', body: 'main', replyTo: '1' })]
        case 5:
          return [call('run_wait', { runIds: 'R1', until: 'all', timeoutMs: '500' })]
        default:
          return 'summary'
      }
    }),
  })
  assert.equal((await post(bot, 'compare')).reply, 'summary')
  await bot.board.drain()
  const children = requests.filter((req) => tail(req).actor !== 'main')
  assert.equal(children.length, 2)
  assert.deepEqual(
    children[0].messages.slice(1, -1).map((m) => m.role),
    ['user', 'assistant', 'tool'],
  )
  assert.doesNotMatch(JSON.stringify(children[0].messages.slice(1)), /agent_start/)
  assert.match(JSON.stringify(tail(children[1]).history.inputs), /main/)
  const parents = requests.filter((req) => tail(req).actor === 'main')
  assert.match(parents[3].messages.at(-1).content, /question/)
  assert.match(parents[5].messages.findLast((m) => m.role === 'tool').content, /reviewed main/)
  assert.equal(main, 6)
  assert.equal(bot.agents.active.size, 0)
  assert.equal(bot.notifications().length, 0)
  assert.equal(bot.agents.pending('one'), undefined)
  assert.equal((await post(bot, '/runinfo R1')).result.evidence, 'path:42')
  assert.ok((await post(bot, '/runinfo R1', 'two')).error)
  bot.db.close()
})

test('a new durable input breaks a long wait immediately and late finish wakes once', async () => {
  const gate = Promise.withResolvers()
  let rounds = 0,
    wakes = 0
  const bot = new Bot({
    api: { endpoint: 'test' },
    adapters: [],
    model: simulated(async (req) => {
      const { actor, events, currentUser } = tail(req)
      if (actor !== 'main') {
        await gate.promise
        return finish('finished')
      }
      if (events?.length) {
        wakes++
        return 'collected'
      }
      if (currentUser === 'new') return 'next'
      if (++rounds === 1) return [call('agent_start', { context: 'spawn', goal: 'slow' })]
      return [call('run_wait', { runIds: 'R1', until: 'all', timeoutMs: '60000' })]
    }),
  })
  const first = post(bot, 'start')
  await until(() => bot.agents.waiters.size)
  assert.equal((await post(bot, 'new')).reply, 'next')
  assert.match((await first).reply, /结束等待/)
  gate.resolve()
  await bot.board.drain()
  await Promise.all(bot.queue.values())
  assert.equal(wakes, 1)
  assert.equal(bot.notifications().length, 1)
  assert.equal(bot.agents.list('one')[0].stale, true)
  assert.ok((await post(bot, '/merge R1')).error)
  bot.db.close()
})

test('bounded workers share slots, snapshot survives compaction, cancellation fences late reports', async () => {
  const db = new DatabaseSync(':memory:')
  const h = new Harness({ db, config: { concurrency: 1, contextChars: 1024 } })
  const { agents: a, board: b, sessions: s } = h
  const jobs = []
  a.execute = (ctx) => new Promise((resolve) => jobs.push({ ctx, resolve }))
  const step = (text) => [
    { role: 'user', content: text },
    { role: 'assistant', content: [{ type: 'text', text: 'ok' }] },
  ]
  s.commit('t', 'main', 'one', step('old'))
  assert.throws(() =>
    s.commit('t', 'main', 'two', [{ role: 'assistant', content: [{ type: 'toolCall', id: 'unpaired' }] }]),
  )
  const first = a.start('t', 'one', 'a', { context: 'fork', goal: 'test' })
  assert.equal(a.start('t', 'one', 'a', { context: 'fork', goal: 'test' }).runId, first.runId)
  a.start('t', 'one', 'b', { goal: 'test' })
  s.commit('t', 'main', 'two', step('x'.repeat(1000)))
  assert.ok(s.snapshot('t').epoch)
  assert.equal(s.read('t', 'main', JSON.parse(jobs[0].ctx.child.snapshot))[0].content, 'old')
  assert.equal(jobs.length, 1)
  assert.equal((await a.wait('t', 'one', ['R1', 'R2'], 'all', 1)).reason, 'timeout')
  const pending = a.wait('t', 'one', 'R1,R2', 'any', 1000)
  a.cancel('t', 'R1')
  assert.equal((await pending).reason, 'cancelled')
  assert.equal(jobs[0].ctx.signal.aborted, true)
  jobs[0].resolve({ reply: 'late' })
  await tick()
  assert.equal(a.get('t', 'R1').state, 'cancelled')
  assert.equal(jobs.length, 2)
  a.send('t', 'A2', 'supplement', 'correction', null, 'm')
  jobs[1].resolve({ reply: 'obsolete' })
  await tick()
  assert.equal(jobs[2].ctx.messages[0].body, 'correction')
  jobs[2].resolve({ reply: 'corrected' })
  await b.drain()
  assert.equal(a.view(a.get('t', 'R2')).summary, 'corrected')
  assert.equal(a.active.size, 0)
  db.close()
})

test('nested goals, per-task and session todos, atomic merge checks versions', async () => {
  const b = new Bot({
    api: { endpoint: 'test' },
    worker: async () => ({ state: 'waiting', summary: 'idle' }),
  })
  await post(b, '/work top')
  await post(b, '/subtask G1 child')
  await b.board.drain()
  assert.equal(b.board.detail('one', 'G2').parent, 'G1')
  await post(b, '/todo G2 one')
  assert.equal((await post(b, '/todo D1 two')).todos[1].parent, 'D1')
  assert.ok((await post(b, '/todo D1 done', 'other')).error)
  assert.equal((await post(b, '/todo D1 done')).todos[0].done, 1)
  await post(b, '/todo session local')
  assert.equal((await post(b, '/todo')).todos.length, 1)
  b.agents.execute = async () => ({ proposal: { summary: 'result', todos: ['from run'] } })
  for (const request of ['x', 'y']) b.agents.start('one', 'test', request, { goal: 'work', taskId: 'G2' })
  await b.board.drain()
  assert.match((await post(b, '/merge R1')).reply, /已采纳/)
  assert.match((await post(b, '/merge R1')).reply, /已经采纳/)
  assert.ok((await post(b, '/merge R2')).error)
  assert.equal(b.board.todos('one', 2).length, 3)
  await b.board.drain()
  b.db.close()
})

test('a queued correction fences even an agent started after the correction arrived', async () => {
  const gate = Promise.withResolvers()
  const bot = new Bot({
    api: { endpoint: 'mock' },
    adapters: [],
    model: simulated(async (req) => {
      if (tail(req).actor !== 'main') return finish('old')
      if (tail(req).currentUser === 'start' && req.messages.at(-1).role === 'user') {
        await gate.promise
        return [call('agent_start', { goal: 'review', context: 'spawn' })]
      }
      return 'ok'
    }),
  })
  const old = post(bot, 'start')
  const correction = post(bot, 'only consider main')
  gate.resolve()
  await Promise.all([old, correction])
  await bot.board.drain()
  await Promise.all(bot.queue.values())
  assert.equal(bot.agents.list('one')[0].stale, true)
  assert.ok((await post(bot, '/merge R1')).error)
  bot.db.close()
})

test('older prompts are paged after compaction, scoped to thread and cut off on forget', async () => {
  const bot = new Bot({
    api: { endpoint: 'mock' },
    adapters: [],
    harness: { contextChars: 1024 },
    model: simulated(() => 'known'),
  })
  await post(bot, '/remember test')
  for (let i = 0; i < 23; i++) await post(bot, 'prompt ' + i)
  const s = bot.harness.sessions
  assert.ok(s.snapshot('one').floor)
  const page = s.recall('one')
  assert.equal(page.entries.length, 20)
  assert.equal(s.recall('one', page.before).entries.at(-1).question, 'prompt 0')
  assert.deepEqual(s.recall('different').entries, [])
  await post(bot, '/forget M1')
  assert.deepEqual(s.recall('one').entries, [])
  bot.db.close()
})

test('two optional runs support any, all, and timeout without a second execution', async () => {
  const h = new Harness({ db: new DatabaseSync(':memory:') })
  const jobs = []
  h.agents.execute = () => new Promise((resolve) => jobs.push(resolve))
  for (const goal of ['A', 'B']) h.agents.start('t', 'in', goal, { goal })
  const ids = ['R1', 'R2']
  assert.equal((await h.agents.wait('t', 'in', ids, 'any', 0)).reason, 'timeout')
  const any = h.agents.wait('t', 'in', ids, 'any', 500)
  jobs[0]({ reply: 'first' })
  const { ready, pending, events } = await any
  assert.equal(ready[0].summary, 'first')
  assert.equal(events.length, 1)
  assert.deepEqual(pending, ['R2'])
  const all = h.agents.wait('t', 'in', ids, 'all', 500)
  jobs[1]({ reply: 'second' })
  const done = await all
  assert.equal(done.ready.length, 2)
  assert.deepEqual(
    done.events.map((m) => m.runId),
    ['R2'],
  )
  assert.equal(jobs.length, 2)
  await h.board.drain()
  h.board.db.close()
})

test('legacy v1 data remains readable, previous thread replies seed the first turn only', async () => {
  const { openStore } = await import('../src/storage.js')
  const { mkdtempSync } = await import('node:fs')
  const { tmpdir } = await import('node:os')
  const { join } = await import('node:path')
  const dbPath = join(mkdtempSync(join(tmpdir(), 'v1-session-')), 'state.sqlite')
  const db = openStore(dbPath, 'legacy', 'personal')
  db.exec(`CREATE TABLE goals(id INTEGER PRIMARY KEY,thread TEXT,goal TEXT,state TEXT,generation INTEGER,summary TEXT,updated INTEGER);
    INSERT INTO goals VALUES(40,'one','task','review',1,'preserved',10);
    INSERT INTO inbox(id,thread,text,answer) VALUES('prior','one','old prompt','{"reply":"old answer"}'),
      ('unrelated','two','private','{"reply":"elsewhere"}');
    CREATE TABLE notes(id INTEGER PRIMARY KEY,thread TEXT,note TEXT);
    INSERT INTO notes VALUES(1,'one','saved');`)
  db.close()
  const calls = []
  const options = {
    dbPath,
    api: { endpoint: 'legacy' },
    adapters: [],
    model: simulated((req) => {
      calls.push(req)
      return 'hello'
    }),
  }
  let bot = new Bot(options)
  await bot.recover({ poll: false })
  await post(bot, 'first')
  bot.db.close()
  bot = new Bot(options)
  await bot.recover({ poll: false })
  await post(bot, 'next')
  assert.equal(bot.board.detail('one', 'G40').summary, 'preserved')
  assert.equal(bot.memory.list('one')[0].text, 'saved')
  assert.equal(tail(calls[0]).history.history[0].reply, 'old answer')
  assert.equal(tail(calls[1]).history.history, undefined)
  assert.equal(JSON.stringify(calls[1]).split('old answer').length, 2)
  assert.doesNotMatch(JSON.stringify(calls), /elsewhere/)
  assert.equal(bot.db.prepare('PRAGMA integrity_check').get().integrity_check, 'ok')
  bot.db.close()
})
