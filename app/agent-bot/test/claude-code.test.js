import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { claudeCodeModel } from '../src/claude-code.js'
import { route } from '../src/router.js'

const settings = join(mkdtempSync(join(tmpdir(), 'proxy-')), 'settings.json')
function write(env) {
  writeFileSync(settings, JSON.stringify({ model: 'kimi-code-cn/k3[1M][1m]', env: {
    ANTHROPIC_BASE_URL: 'http://127.0.0.1:3425', ...env
  }}))
}

function answer() {
  const events = [
    { type: 'message_start', message: { id: 'msg_1', type: 'message', role: 'assistant', content: [],
      model: 'kimi-code-cn/k3', usage: { input_tokens: 4, output_tokens: 0 } } },
    { type: 'content_block_start', index: 0, content_block: { type: 'text', text: '' } },
    { type: 'content_block_delta', index: 0, delta: { type: 'text_delta', text: 'ok' } },
    { type: 'content_block_stop', index: 0 },
    { type: 'message_delta', delta: { stop_reason: 'end_turn' }, usage: { output_tokens: 1 } },
    { type: 'message_stop' }
  ]
  return new Response(events.map(e => 'event: ' + e.type + '\ndata: ' + JSON.stringify(e) + '\n\n').join(''),
    { headers: { 'content-type': 'text/event-stream' } })
}

for (const field of ['ANTHROPIC_AUTH_TOKEN', 'ANTHROPIC_API_KEY']) {
  test('Pi 经 Claude Code 本地代理使用 ' + field, async () => {
    write({ [field]: 'fake-credential' })
    let captured
    const model = claudeCodeModel(settings, async (input, init) => {
      captured = { url: String(input), headers: new Headers(init.headers), body: JSON.parse(init.body), redirect: init.redirect }
      return answer()
    })
    assert.equal(JSON.stringify(model).includes('fake-credential'), false)
    const result = await route(model, { targets: [], documents: [] }, 'hi', {})
    assert.equal(result.reply, 'ok')
    assert.ok(captured.url.startsWith('http://127.0.0.1:3425/v1/messages'))
    assert.equal(captured.redirect, 'error')
    assert.equal(captured.body.model, 'kimi-code-cn/k3')
    assert.ok(captured.body.tools.some(tool => tool.name === 'propose'))
    const bearer = field.endsWith('TOKEN')
    assert.equal(captured.headers.get('authorization'), bearer ? 'Bearer fake-credential' : null)
    assert.equal(captured.headers.get('x-api-key'), bearer ? null : 'fake-credential')
  })
}
test('拒绝外部代理、空凭据与订阅登录令牌', () => {
  for (const cfg of [{ ANTHROPIC_BASE_URL: 'https://example.org', ANTHROPIC_AUTH_TOKEN: 'test' },
    {}, { ANTHROPIC_AUTH_TOKEN: 'sk-ant-oat-fake' }]) {
    write(cfg)
    assert.throws(() => claudeCodeModel(settings))
  }
})
