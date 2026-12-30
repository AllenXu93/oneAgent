import test from 'node:test'
import assert from 'node:assert/strict'
import { once } from 'node:events'
import { mkdtempSync, writeFileSync, symlinkSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createFauxCore, fauxAssistantMessage as msg, fauxToolCall as call } from '@earendil-works/pi-ai'
import { Bot } from '../src/bot.js'
import { makeGateway } from '../src/gateway.js'
import { server } from '../src/http.js'
import { modelConfig } from '../src/router.js'

const target = { machine: 'dev:1', engine: 'codex', cwd: '/repo' }
const ref = 'dev:1:codex:n'
const row = { ...target, native_id: 'n', managed_id: 'm', status: 'in_progress' }
const sessionPath = '/v1/sessions/' + encodeURIComponent(ref)
const turn = { session: ref, turn_id: 't', status: 'completed' }
function fixture(options = {}) {
  const posts = []
  const state = { row, items: [], next: 10, result: { id: 'm', turn_id: 't' } }
  async function http(url, init) {
    const { pathname, searchParams } = new URL(url)
    assert.equal(init.redirect, 'error')
    if (pathname === '/res/v1/web/search') {
      assert.equal(searchParams.get('q'), 'pi sdk')
      assert.deepEqual(init.headers, { 'X-Subscription-Token': 'search-key' })
      return Response.json({ web: { results: [{ title: 'Pi', url: 'https://example.com' }] } })
    }
    assert.equal(init.headers.authorization, 'Bearer gateway-key')
    if (init.method === 'POST') {
      posts.push({ pathname, body: JSON.parse(init.body) })
      if (state.fail) throw Error('timeout')
      return Response.json({ result: state.result, extra: 'ignore' }, { status: 202 })
    }
    if (pathname === '/v1/sessions') {
      assert.equal(searchParams.get('cwd'), '/repo')
      return Response.json({ sessions: [state.row, { ...row, cwd: '/other' }] })
    }
    if (pathname === sessionPath) return Response.json(state.row)
    if (pathname === sessionPath + '/events') return Response.json({ events: [
      { type: 'tool_result', text: 'sensitive' }, { type: 'assistant', text: 'ok' }
    ] })
    if (pathname === '/v1/notifications/completions') {
      state.after = searchParams.get('after')
      return Response.json({ items: state.items, next: state.next })
    }
    throw Error('unexpected ' + url)
  }
  const api = makeGateway({ url: 'http://127.0.0.1', token: 'gateway-key', targets: { repo: target },
    http, docs: options.docs, searchKey: 'search-key' })
  const bot = new Bot({ api, ...options })
  const send = (text, thread = 'dm', id = crypto.randomUUID()) => bot.post({ text, thread, id })
  return { api, bot, send, posts, state }
}

test('只读默认值、会话和文档边界、搜索独立鉴权', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'bot-doc-'))
  const file = join(dir, 'doc')
  writeFileSync(file, 'hello')
  symlinkSync(file, file + '-link')
  const { send, posts, state } = fixture({ docs: { guide: file, link: file + '-link' } })
  assert.equal((await send('/list repo')).sessions.length, 1)
  assert.deepEqual((await send('/read ' + ref)).messages.map(m => m.text), ['ok'])
  assert.equal((await send('/doc guide')).content, 'hello')
  assert.ok((await send('/doc link')).error)
  assert.ok((await send('/doc ../secret')).error)
  assert.equal((await send('/search pi sdk')).results[0].title, 'Pi')
  assert.equal((await send('/run repo test')).confirm, undefined)
  assert.ok((await send('/confirm forged')).error)
  state.row = { ...row, native_id: 'wrong-session' }
  assert.ok((await send('/read ' + ref)).error)
  assert.ok((await send('/send ' + ref + ' test')).error)
  assert.equal(posts.length, 0)
})

test('Pi Agent 真实工具循环，仅提议，确认绑定原对话且重复投递只派一次', async () => {
  assert.equal(modelConfig('deepseek/deepseek-flash').model.id, 'deepseek-flash')
  assert.equal(modelConfig('openai/gpt-5-mini').model.id, 'gpt-5-mini')
  const f = createFauxCore({})
  f.setResponses([
    msg([call('sessions', { target: 'repo' })], { stopReason: 'toolUse' }),
    msg([call('propose', { kind: 'run', key: 'repo', text: '运行测试' })], { stopReason: 'toolUse' })
  ])
  const { send, posts } = fixture({ control: true, model: { model: f.getModel(), streamFn: f.streamSimple } })
  const plan = await send('看一下会话并分配测试', 'dm', 'in-1')
  assert.equal(plan.plan.text, '运行测试')
  assert.equal(f.state.callCount, 2)
  assert.ok((await send(plan.confirm, 'other')).error)
  assert.equal(posts.length, 0)
  const [sent, duplicate] = await Promise.all([send(plan.confirm, 'dm', 'in-2'), send(plan.confirm, 'dm', 'in-2')])
  assert.ok(duplicate.pending)
  assert.equal(sent.state, 'accepted')
  assert.deepEqual(await send(plan.confirm, 'dm', 'in-2'), sent)
  assert.ok((await send(plan.confirm)).error)
  assert.equal(posts.length, 1)
  assert.deepEqual(posts[0], { pathname: '/v1/sessions', body: {
    ...target, prompt: '运行测试', request_id: sent.request
  } })
})

test('追加指令校验工作目录，保留换行，使用队列和稳定 request_id', async () => {
  const { send, posts, state } = fixture({ control: true })
  const plan = await send('/send ' + ref + ' 核对\n结果')
  state.row = { ...row, cwd: '/other' }
  assert.ok((await send(plan.confirm)).error)
  state.row = row
  const sent = await send(plan.confirm)
  assert.equal(sent.receipt.ref, ref)
  assert.deepEqual(posts[0], { pathname: sessionPath + '/messages', body: {
    text: '核对\n结果', queue: true, request_id: sent.request
  } })
})

test('过期、回执丢失、重启后重复消息', async () => {
  const dbPath = join(mkdtempSync(join(tmpdir(), 'bot-db-')), 'test.sqlite')
  const { send, bot, state } = fixture({ control: true, dbPath })
  const old = await send('/run repo A')
  bot.db.exec('UPDATE tasks SET expires=1')
  assert.ok((await send(old.confirm)).error)
  state.fail = true
  const { confirm } = await send('/run repo B')
  const unknown = await send(confirm, 'dm', 'key')
  assert.equal(unknown.state, 'unknown')
  bot.db.close()
  const again = fixture({ control: true, dbPath })
  assert.deepEqual(await again.send(confirm, 'dm', 'key'), unknown)
  assert.ok((await again.send(confirm)).error)
  assert.equal(again.posts.length, 0)
})

test('先建立基线，完成事件先到，延迟绑定 native_id，按轮次去重回到对应对话', async () => {
  const { send, bot, state } = fixture({ control: true })
  await bot.poll()
  assert.equal(state.after, '0')
  const sent = await send((await send('/run repo 测试')).confirm)
  assert.equal(sent.receipt.ref, null)
  state.next = 12
  state.row = { ...row, managed_id: 'other' }
  state.items = [{ ...turn, turn_id: 'other' }, turn]
  await bot.poll()
  assert.equal(state.after, '10')
  assert.equal(bot.notifications().length, 0)
  state.row = row
  state.items = []
  await bot.poll()
  state.items = [turn]
  await bot.poll()
  assert.equal(bot.notifications().length, 1)
  assert.deepEqual(bot.notifications()[0], { id: 1, thread: 'dm', request: sent.request,
    state: 'completed', receipt: { ...sent.receipt, ref } })
  assert.equal(bot.notifications(1).length, 0)
  assert.equal((await send('/tasks')).tasks[0].state, 'completed')
})

test('HTTP 消息鉴权与载荷冲突', async t => {
  const secret = 's'.repeat(32)
  const app = server(fixture().bot, secret)
  app.listen(0, '127.0.0.1')
  await once(app, 'listening')
  t.after(() => app.close())
  const url = 'http://127.0.0.1:' + app.address().port + '/messages'
  const post = (text, key = secret) => fetch(url, { method: 'POST',
    headers: { authorization: 'Bearer ' + key }, body: JSON.stringify({ id: '123', thread: 'dm', text }) })
  assert.equal((await post('/list repo', 'bad')).status, 401)
  assert.equal((await (await post('/list repo')).json()).sessions[0].ref, ref)
  assert.equal((await post('/run repo hi')).status, 400)
})

test('Pi 读取会话后正常回答，工具没有控制入口', async () => {
  const f = createFauxCore({})
  let sawResult = false
  f.setResponses([
    msg([call('read_session', { ref })], { stopReason: 'toolUse' }),
    context => {
      sawResult = JSON.stringify(context.messages.at(-1)).includes('ok')
      return msg('目前在运行')
    }
  ])
  const { send, posts } = fixture({ control: true, model: { model: f.getModel(), streamFn: f.streamSimple } })
  const answer = await send('查询 ' + ref)
  assert.deepEqual(answer, { reply: '目前在运行' })
  assert.equal(sawResult, true)
  assert.deepEqual(posts, [])
})

test('通知精确匹配托管回退标识和失败轮次', async () => {
  const { send, bot, state } = fixture({ control: true })
  state.result.id = 'a'.repeat(24)
  await bot.poll()
  await send((await send('/run repo 测试')).confirm)
  state.items = [{ ...turn, session: 'dev:1:codex:~oneagent-' + state.result.id, status: 'failed' }]
  state.next++
  await bot.poll()
  assert.equal(bot.notifications()[0].state, 'failed')
})
