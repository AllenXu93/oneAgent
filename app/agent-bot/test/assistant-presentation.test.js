import test from 'node:test'
import assert from 'node:assert/strict'
import { Bot } from '../src/bot.js'
import { assistant } from '../src/assistant.js'
import { readingView, preview } from '../src/assistant-reading.js'
import { simulated, call } from '../integration/pi-fixture.js'
const ref = 'demo:codex:12345678-1234-1234-abcd-123456789abc'
test('actual Pi events are visible during reads, recover from committed steps, never log argument bodies', async (t) => {
  const gate = Promise.withResolvers(),
    entered = Promise.withResolvers()
  const secret = 'secret-should-not-render'
  const api = {
    endpoint: 'demo',
    skill: {
      sessions: async () => ({ sessions: [{ ref, title: '发布验证' }] }),
      read: async () => {
        entered.resolve()
        await gate.promise
        return { ref, partial: true, messages: [{ text: secret }] }
      },
    },
  }
  let n = 0
  const raw =
    '**in_progress**  `' + ref + '`\n\n[设计稿](/demo/file.md)\n\n## 核对依据\n- history_msg_0123456789abcdef'
  const model = simulated(() =>
    ++n === 1
      ? [call('sessions', { query: secret, day: 'today', status: 'unfinished' })]
      : n === 2
        ? [call('read_session', { ref })]
        : raw,
  )
  const bot = new Bot({ api, model, shared: true })
  t.after(() => bot.db.close())
  const cfg = { enabled: true, name: 'test' }
  const ask = assistant(bot, cfg)
  const thread_id = ask({ op: 'create', id: 'example001' }).thread_id
  const other = ask({ op: 'create', id: 'example002' }).thread_id
  const open = { op: 'open', thread_id }
  ask({ op: 'send', thread_id, id: 'example003', text: '检查进度' })
  await entered.promise
  const live = ask(open).messages[0]
  gate.resolve()
  assert.deepEqual(
    live.operations.map((s) => s.status),
    ['completed', 'running'],
  )
  assert.equal(live.operations[1].label, '读取会话 · 发布验证')
  await bot.queue.get(thread_id)
  const m = ask(open).messages[0]
  assert.equal(m.reply, raw)
  assert.doesNotMatch(m.reading, /history_msg|12345678|in_progress/)
  assert.match(m.reading, /设计稿/)
  assert.deepEqual(m.sources, [{ ref, title: '发布验证' }])
  assert.equal(m.operations[1].detail, '1 条消息 · 节选')
  assert.equal(JSON.stringify(m.operations).includes(secret), false)
  assert.deepEqual(assistant(bot, cfg)(open).messages[0], m)
  assert.deepEqual(ask({ ...open, thread_id: other }).messages, [])
})
test('reading view keeps file destinations and coverage and skips code samples', () => {
  const body =
    '产出：设计稿 `/Users/example/work/output/workbench-v0.2.md` 和 `components.example.yaml`（turn `history_msg_1234567890abcd`）。\n\n核对依据\n- 仅覆盖部分记录。'
  const clean = readingView(body, '找到会话')
  assert.match(clean, /\[workbench-v0.2.md\]\(\/Users\/example\/work\/output\/workbench-v0.2.md\)/)
  assert.match(clean, /部分/)
  assert.equal(readingView(body, '请展示原文'), '')
  assert.equal(readingView('```\n' + body + '\n```', '报告'), '')
  assert.equal(preview('Bearer xyz'), '')
})
test('application errors are shown as failed steps without echoing details', async (t) => {
  const bot = new Bot({
    shared: true,
    api: { endpoint: 'demo' },
    model: simulated((r) =>
      r.messages.at(-1).role === 'tool' ? '无法完成' : [call('read_session', { ref })],
    ),
  })
  t.after(() => bot.db.close())
  const ask = assistant(bot, { enabled: true, name: 'test' })
  const thread_id = ask({ op: 'create', id: 'failure001' }).thread_id
  ask({ op: 'send', thread_id, id: 'failure002', text: '查看进展' })
  await bot.queue.get(thread_id)
  assert.equal(ask({ op: 'open', thread_id }).messages[0].operations[0].status, 'failed')
})
test('plain titles in a list answer open only verified sessions, including homonyms', async (t) => {
  const sessions = [
    { ref, title: '发布验证' },
    { ref: 'cloud:codex:2', title: '发布验证' },
    { ref: 'cloud:codex:3', title: '校对设计稿' },
    { ref: 'cloud:codex:4', title: '非引用条目' },
  ]
  let turn = 0
  const bot = new Bot({
    shared: true,
    api: {endpoint: 'demo', skill: {sessions: async () => ({sessions})}},
    model: simulated(() => ++turn === 1 ? [call('sessions', {})] : '发布验证、校对设计稿。demo:codex:unknown'),
  })
  t.after(() => bot.db.close())
  const ask = assistant(bot, {enabled: true, name: 'test'})
  const thread_id = ask({op: 'create', id: 'sources001'}).thread_id
  ask({op:'send',thread_id,id:'sources002',text:'列一下会话'})
  await bot.queue.get(thread_id)
  assert.deepEqual(ask({op:'open',thread_id}).messages[0].sources, sessions.slice(0,3))
})
