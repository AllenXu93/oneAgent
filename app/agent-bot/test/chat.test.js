import assert from 'node:assert/strict'
import { execFile } from 'node:child_process'
import { once } from 'node:events'
import { PassThrough } from 'node:stream'
import test from 'node:test'
import { promisify } from 'node:util'
import { Bot } from '../src/bot.js'
import { chatInput, decodeChatLine } from '../src/chat-input.js'
import { server } from '../src/http.js'

test('TTY pastes stay in order and wait for Enter, even when markers span packets', () => {
  const input = Object.assign(new PassThrough(), {
    isTTY: true,
    setRawMode(value) {
      this.raw = value
    },
  })
  const output = new PassThrough()
  let screen = ''
  output.on('data', (chunk) => (screen += chunk))
  const rl = chatInput(input, output)
  const lines = []
  rl.on('line', (line) => lines.push(decodeChatLine(line)))
  input.write('前缀\x1b[2')
  input.write('00~今天\r\n按 workspace 分组\r')
  input.write('核对证据。\x1b[20')
  input.write('1~')
  assert.deepEqual(lines, [])
  input.write('\r')
  input.write('第一行\n第二行')
  assert.equal(lines.length, 1)
  input.write('\r')
  input.write('/status\r')
  rl.close()
  assert.deepEqual(lines, ['前缀今天\n按 workspace 分组\n核对证据。', '第一行\n第二行', '/status'])
  assert.equal(input.raw, false)
  assert.ok(screen.endsWith('\x1b[?2004l'))
})

test(
  'authenticated async receipts, polling, queue and CLI history bypass a slow turn without replay',
  { timeout: 10000 },
  async (t) => {
    const bot = new Bot({ api: { endpoint: 'mock' } })
    const gate = Promise.withResolvers()
    const calls = []
    bot.harness.turn = async ({ progress, text }) => {
      calls.push(text)
      if (text === 'slow') {
        progress('正在查第 3 页')
        await gate.promise
      }
      if (text === 'failure') return { error: '查询超时' }
      return { reply: 'answer-' + text }
    }
    const secret = 'x'.repeat(32)
    const app = server(bot, secret)
    app.listen(0, '127.0.0.1')
    await once(app, 'listening')
    t.after(async () => {
      gate.resolve()
      await Promise.allSettled(bot.queue.values())
      app.close()
      bot.db.close()
    })
    const port = String(app.address().port)
    const root = 'http://127.0.0.1:' + port
    const headers = { authorization: 'Bearer ' + secret }
    const thread = 'local.cli'
    const post = (id, text = id) =>
      fetch(root + '/messages', {
        method: 'POST',
        headers: { ...headers, prefer: 'respond-async' },
        body: JSON.stringify({ thread, id, text }),
      })
    const get = (path) => fetch(root + path, { headers })
    const cli = async (command) =>
      (
        await promisify(execFile)(process.execPath, ['src/chat.js', command], {
          env: { PORT: port, BOT_SECRET: secret, BOT_CONTROL: '1' },
        })
      ).stdout
    await bot.post({ thread, id: 'one', text: 'first' })
    const ack = await post('slow')
    assert.equal(ack.status, 202)
    assert.equal(ack.headers.get('preference-applied'), 'respond-async')
    assert.equal((await ack.json()).seq, 2)
    const location = ack.headers.get('location')
    assert.equal((await fetch(root + location)).status, 401)
    assert.equal((await get('/messages?thread=other&id=slow')).status, 404)
    const working = await (await get(location)).json()
    assert.equal(working.status, 'running')
    assert.equal(working.stage, '正在查第 3 页')
    assert.equal((await post('slow')).status, 202)
    assert.equal((await post('slow', 'changed')).status, 400)
    const queued = await (await post('later')).json()
    assert.equal(queued.status, 'queued')
    assert.equal(queued.ahead, 1)
    assert.match(await cli('/status'), /正在查第 3 页，另有 1 条排队/)
    assert.match(await cli('/last 1'), /answer-first/)
    assert.match(await cli('/last'), /answer-first/)
    assert.equal((await fetch(root + '/chat-status?thread=local.cli')).status, 401)
    assert.doesNotMatch(await (await get('/chat-status?thread=other&last=1')).text(), /answer-first/)
    assert.deepEqual(calls, ['first', 'slow'])
    gate.resolve()
    await Promise.all(bot.queue.values())
    const done = await get(location)
    assert.equal(done.status, 200)
    assert.equal(done.headers.get('cache-control'), 'no-store')
    const result = await done.json()
    assert.equal(result.status, 'completed')
    assert.equal(result.result.reply, 'answer-slow')
    assert.deepEqual(await (await post('slow')).json(), result)
    assert.deepEqual(calls, ['first', 'slow', 'later'])
    await bot.post({ thread, id: 'failure', text: 'failure' })
    const failure = await (await get('/messages?thread=local.cli&id=failure')).json()
    assert.equal(failure.status, 'failed')
    assert.equal(failure.result.error, '查询超时')
    assert.equal(bot.engine.sql('SELECT count(*) AS n FROM inbox').get().n, 4)
  },
)
