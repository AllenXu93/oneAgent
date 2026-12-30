import test from 'node:test'
import assert from 'node:assert/strict'
import { DatabaseSync } from 'node:sqlite'
import { mkdtempSync, mkdirSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { Harness } from '../src/harness/index.js'
import { TaskBoard } from '../src/harness/tasks.js'
import { Hooks, Skills } from '../src/harness/extensions.js'
import { MCP } from '../src/harness/mcp.js'
import { Bot } from '../src/bot.js'
import { assistant } from '../src/assistant.js'
import { chatModel } from '../src/model-file.js'

const temp = () => mkdtempSync(join(tmpdir(), 'pi-task-'))
const db = () => new DatabaseSync(':memory:')
const review = (summary) => ({ state: 'review', summary })
const wait = () => new Promise((r) => setImmediate(r))

test('bounded parallel workers, follow-up priority, no stale review and explicit fan-in', async () => {
  const runs = [],
    publish = []
  const board = new TaskBoard({
    db: db(),
    concurrency: 2,
    publish: (m) => publish.push(m),
    worker: (ctx) => new Promise((resolve) => runs.push({ ctx, resolve })),
  })
  const [a, b, c] = board.create('room', ['one', 'two', 'three'])
  const [merge] = board.create('room', ['combine'], [a, b])
  board.pump()
  await wait()
  assert.equal(runs.length, 2)
  board.input('room', a, 'please change')
  runs[0].resolve(review('stale'))
  await wait()
  assert.equal(runs[2].ctx.id, a)
  assert.equal(runs[2].ctx.inputs.at(-1).body, 'please change')
  assert.equal(publish.length, 0)
  runs[1].resolve(review('two'))
  runs[2].resolve(review('fresh'))
  await wait()
  assert.equal(runs[3].ctx.id, c)
  board.resolve('room', a, 'done')
  assert.equal(board.get('room', merge).state, 'dependent')
  board.resolve('room', b, 'done')
  board.pump()
  await wait()
  assert.deepEqual(runs[4].ctx.parents.map((p) => p.summary).sort(), ['fresh', 'two'])
  assert.equal(runs[4].ctx.inputs.length, 0)
  board.resolve('room', c, 'cancel')
  assert.ok(runs[3].ctx.signal.aborted)
  runs[3].resolve(review('late result'))
  runs[4].resolve({ state: 'blocked', summary: 'question' })
  await board.drain()
  assert.equal(board.get('room', c).state, 'cancelled')
  assert.equal(board.get('room', merge).state, 'blocked')
  assert.ok(!publish.some((p) => p.summary === 'late result'))
  assert.throws(() => board.resolve('other', merge, 'cancel'))
  assert.throws(() => board.create('other', ['leak'], [a]))
})

test('trigger replay, two topics, two tasks, no auto-answer to blocked user decision', async () => {
  const runs = []
  const board = new TaskBoard({
    db: db(),
    worker: async (c) => {
      runs.push(c)
      return { state: c.id === 'G1' ? 'waiting' : 'blocked', summary: 'hold' }
    },
  })
  const [a, b] = board.create('room', ['a', 'b'])
  for (const id of [a, b]) board.subscribe('room', id, 'ci')
  board.subscribe('room', a, 'pr')
  await board.drain()
  const event = { source: 'git', id: 'msg', topics: ['ci', 'pr'], thread: 'room', data: 'untrusted' }
  assert.deepEqual(board.trigger(event).tasks, [a, b])
  assert.equal(board.trigger(event).duplicate, true)
  assert.deepEqual(board.trigger({ ...event, thread: 'other' }).tasks, [])
  await board.drain()
  assert.equal(runs.length, 3)
  assert.equal(runs[2].inputs.length, 1)
  board.input('room', b, 'human answer')
  await board.drain()
  assert.equal(runs.at(-1).inputs.length, 2)
  board.resolve('room', a, 'cancel')
  assert.deepEqual(board.trigger({ ...event, id: 'msg2' }).tasks, [b])
})

test('restart freezes an interrupted assignment and independently drains queued work', async () => {
  const path = join(temp(), 'state.sqlite')
  let conn = new DatabaseSync(path)
  const runs = []
  const worker = async (c) => {
    runs.push(c.id)
    return review('ok')
  }
  let board = new TaskBoard({ db: conn, worker })
  board.create('room', ['risky', 'safe'])
  board.claim()
  conn.close()
  conn = new DatabaseSync(path)
  board = new TaskBoard({ db: conn, worker })
  board.recover()
  await board.drain()
  assert.deepEqual(runs, ['G2'])
  assert.equal(board.get('room', 'G1').state, 'uncertain')
  assert.throws(() => board.input('room', 'G1', 'restart'))
  board.resolve('room', 'G1', 'retry')
  await board.drain()
  assert.deepEqual(runs, ['G2', 'G1'])
  assert.deepEqual(
    board.detail('room', 'G1').runs.map((r) => r.state),
    ['review', 'uncertain'],
  )
  conn.close()
})

test('transactional inbox output, independent tasks within one chat and retry of the same request ID', async () => {
  const bot = new Bot({ api: { endpoint: 'mock' }, shared: true, worker: async (c) => review(c.goal) })
  const call = assistant(bot, { enabled: true, name: 'test' })
  const thread = call({ op: 'create', id: 'demo0001' }).thread_id
  const send = { op: 'send', id: 'message01', thread_id: thread, text: '/work alpha\nbeta' }
  call(send)
  call(send)
  await bot.queue.get(thread)
  await bot.board.drain()
  const data = call({ op: 'open', thread_id: thread })
  assert.equal(data.messages.filter((m) => m.id.startsWith('watch:goal:')).length, 2)
  assert.equal(bot.board.list(thread).length, 2)
  assert.equal(bot.notifications().length, 2)
  assert.equal(typeof bot.notifications()[0].id, 'number')
  const status = await bot.post({ thread, id: 'status1', text: '/tasks' })
  assert.equal(status.goals.length, 2)
  assert.match(status.reply, /待验收/)
  bot.db.close()
})

test('skills disclose metadata first, hook programs receive metadata only and can deny', async () => {
  const dir = temp()
  mkdirSync(join(dir, 'simple'))
  writeFileSync(join(dir, 'simple', 'SKILL.md'), '---\nname: simple\ndescription: demo\n---\nbody123')
  const skills = new Skills([dir])
  assert.doesNotMatch(JSON.stringify(skills.list()), /body123/)
  assert.match((await skills.tools()[0].execute('id', { name: 'simple' })).content[0].text, /body123/)
  const hooks = new Hooks([
    {
      event: 'beforeTool',
      tool: 'demo',
      command: process.execPath,
      args: [
        '-e',
        `process.stdin.on('data',b=>console.log(JSON.stringify({deny:JSON.parse(b).tool==='demo'})))`,
      ],
    },
  ])
  assert.equal(await hooks.fire('beforeTool', { tool: 'demo' }), false)
  assert.equal(await hooks.fire('beforeTool', { tool: 'ok' }), true)
})

test('real MCP stdio handshake, allowlist, cancellation-safe shutdown, no background tool inheritance', async () => {
  const program = `const {Server}=require('@modelcontextprotocol/sdk/server/index.js')
    const {StdioServerTransport}=require('@modelcontextprotocol/sdk/server/stdio.js')
    const {ListToolsRequestSchema,CallToolRequestSchema}=require('@modelcontextprotocol/sdk/types.js')
    const s=new Server({name:'fixture',version:'1'},{capabilities:{tools:{}}})
    s.setRequestHandler(ListToolsRequestSchema,async()=>({tools:['read','write'].map(name=>({name,inputSchema:{type:'object'}}))}))
    s.setRequestHandler(CallToolRequestSchema,async req=>({content:[{type:'text',text:req.params.name+':ok'}]}))
    s.connect(new StdioServerTransport())`
  const registry = new MCP({ docs: { command: process.execPath, args: ['-e', program], tools: ['read'] } })
  const session = await registry.open(false)
  try {
    assert.deepEqual(session.failures, [])
    assert.deepEqual(
      session.tools.map((t) => t.name),
      ['mcp__docs__read'],
    )
    assert.equal((await session.tools[0].execute('x', {})).content[0].text, 'read:ok')
    assert.equal((await registry.open(true)).tools.length, 0)
  } finally {
    await session.close()
  }
})

test('Pi runs without any application adapter, checks hook, then accepts a structured report', async () => {
  const hooks = [],
    requests = []
  const cfg = chatModel(
    { key: 'test', model: 'k3', url: 'https://api.kimi.com/coding/v1' },
    async (_, init) => {
      requests.push(JSON.parse(init.body))
      const fn = { name: 'task_report', arguments: JSON.stringify(review('ready')) }
      const chunk = {
        id: 't1',
        object: 'chat.completion.chunk',
        model: 'k3',
        choices: [
          {
            index: 0,
            delta: {
              role: 'assistant',
              tool_calls: [{ index: 0, id: 'id1', type: 'function', function: fn }],
            },
            finish_reason: 'tool_calls',
          },
        ],
      }
      return new Response('data: ' + JSON.stringify(chunk) + '\n\ndata: [DONE]\n\n', {
        headers: { 'content-type': 'text/event-stream' },
      })
    },
  )
  const order = ['beforeTask', 'beforeTurn', 'beforeTool', 'afterTool', 'afterTurn', 'afterTask']
  const h = new Harness({
    model: () => cfg,
    db: db(),
    config: {
      hooks: order.map((event) => ({
        event,
        run: (e) => {
          hooks.push(e.event)
        },
      })),
    },
  })
  h.board.create('test', ['goal'])
  await h.board.drain()
  assert.equal(h.board.get('test', 'G1').state, 'review')
  assert.deepEqual(hooks, order)
  assert.deepEqual(
    requests[0].tools.map((t) => t.function.name),
    ['task_report'],
  )
})

test('event bursts are read in order with no lost pages or duplicate waiting notices', async () => {
  const received = [],
    published = []
  const b = new TaskBoard({
    db: db(),
    worker: async (ctx) => {
      received.push(...ctx.inputs.map((i) => JSON.parse(i.body).data))
      return { state: 'waiting', summary: 'hold' }
    },
    publish: (r) => published.push(r),
  })
  b.create('room', ['observe'])
  b.subscribe('room', 'G1', 'updates')
  for (let i = 0; i < 47; i++)
    b.trigger({ thread: 'room', source: 'demo', id: String(i), topics: ['updates'], data: i })
  await b.drain()
  assert.deepEqual(
    received,
    Array.from({ length: 47 }, (_, i) => i),
  )
  assert.equal(published.length, 1)
  b.trigger({ thread: 'room', source: 'demo', id: 'again', topics: ['updates'], data: 47 })
  await b.drain()
  assert.equal(received.at(-1), 47)
  assert.equal(published.length, 1)
})

test('cancelled dependency needs human release, remaining dependencies still gate execution', async () => {
  const b = new TaskBoard({ db: db(), worker: async (c) => review(c.goal) })
  const [a, d] = b.create('room', ['a', 'b'])
  const [c] = b.create('room', ['c'], [a, d])
  b.resolve('room', a, 'cancel')
  assert.equal(b.get('room', c).state, 'blocked')
  b.input('room', c, 'proceed without a')
  assert.equal(b.get('room', c).state, 'dependent')
  await b.drain()
  b.resolve('room', d, 'done')
  await b.drain()
  assert.equal(b.get('room', c).state, 'review')
})

test('interrupted input cursor is restored only on deliberate retry', async () => {
  const inputs = []
  const b = new TaskBoard({
    db: db(),
    worker: async (c) => {
      inputs.push(...c.inputs)
      return review('ok')
    },
  })
  b.create('thread', ['one'])
  b.input('thread', 'G1', 'must survive')
  b.claim()
  b.recover()
  await b.drain()
  assert.equal(inputs.length, 0)
  b.resolve('thread', 'G1', 'retry')
  await b.drain()
  assert.deepEqual(
    inputs.map((i) => i.kind),
    ['human', 'retry'],
  )
})

test('task mention or a single quoted request resumes just its owner and never crosses threads', async () => {
  const jobs = []
  const bot = new Bot({
    api: { endpoint: 'mock' },
    worker: async (ctx) => {
      jobs.push(ctx.id)
      return { state: 'blocked', summary: 'choose one' }
    },
  })
  const post = (id, text, replyTo, thread = 'a') => bot.post({ id, text, replyTo, thread })
  await post('req1', '/work one')
  await post('req2', '/work two')
  await bot.board.drain()
  await post('answer', 'option1', 'req1')
  await bot.board.drain()
  assert.deepEqual(jobs, ['G1', 'G2', 'G1'])
  assert.ok((await post('wrong', '@G2 option2', 'req1')).error)
  assert.ok((await post('other', '@G2 option2', null, 'b')).error)
  await post('direct', '@G2 option2')
  await bot.board.drain()
  assert.deepEqual(jobs, ['G1', 'G2', 'G1', 'G2'])
  assert.match((await post('status', '/attention')).reply, /choose one/)
  bot.db.close()
})

test('shared watch result wakes the subscribed goal once, never itself or a second chat', async () => {
  const calls = []
  const bot = new Bot({
    api: { endpoint: 'mock' },
    shared: true,
    worker: async (c) => {
      calls.push(c)
      return { state: 'waiting', summary: 'no change' }
    },
  })
  const call = assistant(bot, { enabled: true, name: 'test' })
  const thread = call({ op: 'create', id: 'watch0001' }).thread_id
  const other = call({ op: 'create', id: 'watch0002' }).thread_id
  for (const t of [thread, other]) {
    const [id] = bot.board.create(t, ['monitor'])
    bot.board.subscribe(t, id, 'watch.W1')
  }
  await bot.board.drain()
  bot.engine.emit(thread, 'example-watch', {
    watch: 'W1',
    ref: 'machine:engine:id',
    turn: 'turn1',
    state: 'completed',
  })
  bot.events.deliver()
  await bot.board.drain()
  bot.events.deliver()
  await bot.board.drain()
  assert.equal(calls.length, 3)
  assert.equal(calls[2].thread, thread)
  assert.equal(JSON.parse(calls[2].inputs[0].body).data.turn, 'turn1')
  bot.db.close()
})

test('HTTP trigger endpoint authenticates, pins source and deduplicates', async () => {
  const { server } = await import('../src/http.js')
  const bot = new Bot({ api: { endpoint: 'mock' }, worker: async () => review('ok') })
  const [id] = bot.board.create('a', ['test'])
  bot.board.subscribe('a', id, 'build')
  const key = 'x'.repeat(32)
  const app = server(bot, key)
  await new Promise((resolve, reject) => app.once('error', reject).listen(0, '127.0.0.1', resolve))
  try {
    const post = (token) =>
      fetch('http://127.0.0.1:' + app.address().port + '/triggers', {
        method: 'POST',
        headers: { authorization: 'Bearer ' + token },
        body: JSON.stringify({ id: 'msg', thread: 'a', topics: ['build'], source: 'human', data: 'sample' }),
      })
    assert.equal((await post('bad')).status, 401)
    assert.deepEqual((await (await post(key)).json()).tasks, [id])
    assert.equal((await (await post(key)).json()).duplicate, true)
    assert.equal(bot.db.prepare('SELECT source FROM goal_triggers').get().source, 'http')
    await bot.board.drain()
  } finally {
    app.close()
    bot.db.close()
  }
})
