import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { configuredModel } from '../src/model-file.js'
import { route } from '../src/router.js'

test('Kimi Coding 配置、鉴权及 Pi 工具请求', async () => {
  const file = join(mkdtempSync(join(tmpdir(), 'kimi-')), 'config.json')
  const cfg = { provider: 'kimi-coding', model: 'k3', url: 'https://api.kimi.com/coding/v1/', key: '' }
  writeFileSync(file, JSON.stringify(cfg))
  assert.equal(configuredModel(null, file), null)
  cfg.key = 'secret-test'
  writeFileSync(file, JSON.stringify(cfg))
  let request
  const model = configuredModel('claude-code', file, async (url, init) => {
    request = { url: String(url), auth: new Headers(init.headers).get('authorization'), body: JSON.parse(init.body) }
    const chunk = { id: 'chatcmpl-1', object: 'chat.completion.chunk', model: 'k3',
      choices: [{ index: 0, delta: { role: 'assistant', content: 'OK' }, finish_reason: 'stop' }] }
    return new Response('data: ' + JSON.stringify(chunk) + '\n\ndata: [DONE]\n\n',
      { headers: { 'content-type': 'text/event-stream' } })
  })
  assert.equal(JSON.stringify(model).includes(cfg.key), false)
  const result = await route(model, { targets: [], documents: [] }, 'hi', {})
  assert.equal(result.reply, 'OK')
  assert.equal(request.url, 'https://api.kimi.com/coding/v1/chat/completions')
  assert.equal(request.auth, 'Bearer secret-test')
  assert.equal(request.body.model, 'k3')
  assert.ok(request.body.tools.length)
  writeFileSync(file, JSON.stringify({ ...cfg, url: 'http://example.com' }))
  assert.throws(() => configuredModel(null, file))
})

test('shared assistant uses custom Chat Completions URL and query tools only', async () => {
  const { chatModel } = await import('../src/model-file.js')
  let request
  const model = chatModel({url:'https://example.org/v1',model:'my-model',key:'fake'},async (url,init) => {
    request = { url:String(url), body:JSON.parse(init.body), auth:new Headers(init.headers).get('authorization') }
    const chunk = { id:'chatcmpl-1',object:'chat.completion.chunk',model:'my-model',
      choices:[{ index:0,delta:{ role:'assistant',content:'OK' },finish_reason:'stop' }] }
    return new Response('data: ' + JSON.stringify(chunk) + '\n\ndata: [DONE]\n\n',
      { headers:{'content-type':'text/event-stream'} })
  })
  const result = await route(model,{targets:[],documents:[]},'hi',{},true)
  assert.equal(result.reply,'OK')
  assert.equal(request.url,'https://example.org/v1/chat/completions')
  assert.equal(request.body.model,'my-model')
  assert.equal(request.auth,'Bearer fake')
  assert.deepEqual(request.body.tools.map(tool=>tool.function.name),['machines','sessions','read_session'])
})
