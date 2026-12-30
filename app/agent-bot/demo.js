// Scripted model and Gateway. No sockets, credentials or external actions.
import { createFauxCore, fauxAssistantMessage, fauxToolCall } from '@earendil-works/pi-ai'
import { makeGateway } from './src/gateway.js'
import { Bot } from './src/bot.js'

const f = createFauxCore({})
const text = '检查最近的测试失败，只报告原因'
f.setResponses([fauxAssistantMessage(fauxToolCall('propose', { kind: 'run', key: 'repo', text }),
  { stopReason: 'toolUse' })])
const api = makeGateway({
  url: 'http://localhost', token: 'demo', targets: { repo: { machine: 'dev', engine: 'codex', cwd: '/repo' } },
  async http(url, init) {
    if (init.method === 'POST') return Response.json({ result: { id: 'demo', native_id: 'abc', turn_id: 't1' } })
    const first = new URL(url).searchParams.get('after') === '0'
    return Response.json(first ? { items: [], next: 1 } :
      { items: [{ session: 'dev:codex:abc', turn_id: 't1', status: 'completed' }], next: 2 })
  }
})
const bot = new Bot({ api, control: true, model: { model: f.getModel(), streamFn: f.streamSimple } })
async function say(text) {
  console.log('\n用户 >', text)
  const result = await bot.post({ thread: 'demo', id: crypto.randomUUID(), text })
  console.log('bot >', result)
  return result
}
console.log('离线演示 · 模型和执行结果均为模拟数据')
await bot.poll()
const preview = await say('让 repo 上的 Codex ' + text)
await say(preview.confirm)
await bot.poll()
console.log('\n轮次通知 >', bot.notifications())
await say('/task ' + preview.ticket)
await say('/accept ' + preview.ticket)
