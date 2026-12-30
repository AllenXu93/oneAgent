import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createFauxCore, fauxAssistantMessage as msg, fauxToolCall as call } from '@earendil-works/pi-ai'
import { Bot } from '../src/bot.js'
import { makeGateway } from '../src/gateway.js'
import { today } from '../src/fleet.js'

const oldTime = '2026-11-09T12:11:53Z'
const old = { machine: 'remote:1', engine: 'codex', native_id: 'old', cwd: '/repo', title: 'AgentsView',
  started_at: oldTime, updated_at: '2026-11-10T06:35:58Z', status: 'completed' }
const ref = 'remote:1:codex:old'
const event = { type: 'user', text: '调研 AgentsView', ts: oldTime }
const say = (bot, text, thread = 'a') => bot.post({ text, thread, id: crypto.randomUUID() })
function fixture(extra = {}) {
  const writes = []
  const row = { ...old }
  const sessions = [row, { ...old, native_id: 'later', updated_at: new Date(2026,11,29,0,1).toISOString() }]
  const api = makeGateway({ url: 'http://localhost', token:'x',
    async http(url, init) {
      const { pathname, searchParams } = new URL(url)
      if (init.method === 'POST') {
        writes.push({ pathname, body: JSON.parse(init.body) })
        return Response.json({ result: { id: 'm', turn_id: 't', native_id: 'old' } })
      }
      if (pathname === '/v1/machines') return Response.json([{ machine: 'remote:1' }, { machine: 'else' }])
      if (pathname === '/v1/sessions') {
        assert.equal(searchParams.get('limit'), '0')
        return Response.json({ sessions })
      }
      if (pathname.endsWith('/events')) {
        assert.equal(searchParams.get('all'), 'true')
        return Response.json({ events: [event, ...Array(24).fill({ type:'usage' }),
          { type:'assistant', text:'PR #40', ts:old.updated_at }] })
      }
      if (pathname.endsWith('/completions')) return Response.json({ next: 2, items: [
        { id: 2, turn_id: 't', session: ref, status: 'completed' }] })
      return Response.json(row)
    }
  })
  const bot = new Bot({ api, control: true, ...extra })
  return { bot, writes, row, sessions }
}

test('无别名可发现所有机器，按本地新建/更新日期筛选后分页，读首尾时间', async () => {
  const { bot, sessions } = fixture()
  assert.equal((await say(bot, '/machines')).machines.length, 2)
  const day = await say(bot, '/list 2026-12-29')
  assert.equal(day.total, 1)
  assert.equal(day.sessions[0].ref, 'remote:1:codex:later')
  assert.equal((await say(bot, '/list 2026-12-29 started')).total, 0)
  assert.ok((await say(bot, '/list 2026-02-31')).error)
  sessions.unshift(...Array(65).fill(old))
  assert.equal((await say(bot, '/list 2026-12-29')).total, 1)
  assert.equal((await say(bot, '/list offset=60')).sessions.length, 7)
  const result = await say(bot, '/read ' + ref)
  assert.deepEqual(result.messages.map(m => m.text), ['调研 AgentsView','PR #40'])
  assert.equal(result.messages[0].ts, result.started_at)
  assert.ok(result.timezone)
  bot.db.close()
})

test('新发现的会话可以派单、目录漂移时拒绝、恢复后无需别名也能结算', async () => {
  const dbPath = join(mkdtempSync(join(tmpdir(),'fleet-')), 'bot.sqlite')
  const { bot, writes, row } = fixture({ dbPath })
  const preview = await say(bot, '/send ' + ref + ' check')
  row.cwd = '/different'
  assert.ok((await say(bot, preview.confirm)).error)
  assert.equal(writes.length, 0)
  row.cwd = old.cwd
  assert.equal((await say(bot, preview.confirm)).state, 'accepted')
  assert.equal(writes.length, 1)
  assert.equal(writes[0].body.queue, true)
  bot.db.close()
  const { bot: next } = fixture({ dbPath })
  await next.recover()
  assert.equal((await say(next, '/task T1')).state, 'completed')
  const plan = await say(next, '/run ' + ref + ' go')
  assert.equal(plan.plan.machine,'remote:1')
  assert.equal(plan.plan.cwd,'/repo')
  assert.equal((await say(next, '/run else:codex:/dir go')).plan.cwd,'/dir')
  assert.ok((await say(next, '/run fake:codex:/dir go')).error)
  next.db.close()
})

test('显式记忆跨重启，同一对话可用，跨对话不可读写，遗忘后不再注入', async () => {
  const dbPath = join(mkdtempSync(join(tmpdir(),'memo-')), 'bot.sqlite')
  const { bot } = fixture({ dbPath })
  assert.equal((await say(bot,'记住：短格式')).remembered, 'M1')
  assert.equal((await say(bot,'/remember 短格式')).remembered, 'M1')
  bot.db.close()
  const f = createFauxCore({})
  const contexts = []
  f.setResponses([0,1].map(() => ctx => { contexts.push(JSON.stringify(ctx.messages)); return msg('ok') }))
  const { bot: next } = fixture({ dbPath, model:{ model:f.getModel(),streamFn:f.streamSimple } })
  assert.equal((await say(next,'/memory')).memory.length,1)
  assert.equal((await say(next,'/memory','b')).memory.length,0)
  assert.ok((await say(next,'/forget M1','b')).error)
  await say(next,'hi')
  await say(next,'/forget M1')
  await say(next,'hi again')
  assert.match(contexts[0], /短格式/)
  assert.doesNotMatch(contexts[1], /短格式/)
  next.db.close()
})

test('只读 Bash 支持管道，禁止路径、变量展开、重定向及任意程序', async () => {
  const { bot } = fixture()
  assert.equal((await say(bot,'/bash pwd | wc -l')).output.trim(), '1')
  for (const command of ['cat .env','ls /','pwd; id','date > out','ls | head -n 1 .env','pwd | $(whoami)','env','git config -l']) {
    assert.ok((await say(bot, '/bash ' + command)).error)
  }
  bot.db.close()
})

test('Pi 查今天即便没有传 day 也不混入旧会话', async () => {
  const f = createFauxCore({})
  let result
  f.setResponses([msg([call('sessions', {})], { stopReason:'toolUse' }),
    ctx => { result = JSON.stringify(ctx.messages.at(-1)); return msg('ok') }])
  const { bot, sessions } = fixture({ model:{ model:f.getModel(),streamFn:f.streamSimple } })
  sessions[0].updated_at = '2001-10-01T00:00:00Z'
  sessions[1].updated_at = new Date().toISOString()
  await say(bot, '看看我今天的 session')
  assert.match(result, new RegExp(today()))
  assert.doesNotMatch(result, /codex:old/)
  bot.db.close()
})
