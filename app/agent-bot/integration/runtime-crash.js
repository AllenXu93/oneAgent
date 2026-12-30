// Executed only by the isolated restart tests. No real models or external writes.
import { appendFileSync } from 'node:fs'
import { Bot } from '../src/bot.js'
import { tool } from '../src/harness/extensions.js'
import { simulated, call, tail } from './pi-fixture.js'

const [, , dbPath, mode] = process.argv
const die = () => process.kill(process.pid, 'SIGKILL')
const record = (value) => appendFileSync(dbPath + '.log', value + '\n')
const adapter = () => ({
  tools: [
    tool('effect', 'mock write', [], () => {
      record('write')
      die()
    }),
  ],
})
const model = simulated((req) => {
  const { actor, events, restored } = tail(req)
  if (actor !== 'main') {
    record('child')
    if (mode === 'question')
      return [call('agent_send', { target: 'parent', kind: 'question', body: 'branch?' })]
    if (mode === 'wait') return new Promise(() => {})
    return [call('agent_finish', { summary: 'verified', evidence: 'path:1' })]
  }
  if (mode === 'effect') return [call('effect')]
  if (mode === 'boot') {
    if (req.messages.some((m) => m.tool_call_id === 'run_wait')) record('history')
    record(restored ? 'restored ' + restored.reason : 'notice ' + events.length)
    return 'reported'
  }
  if (mode === 'wait' || mode === 'received') {
    if (req.messages.some((m) => m.tool_call_id === 'run_wait')) die()
    if (!req.messages.some((m) => m.role === 'tool'))
      return [call('agent_start', { goal: 'check', context: 'fork' })]
    return [call('run_wait', { runIds: 'R1', until: 'all', timeoutMs: '30000' })]
  }
  return 'finished'
})
const bot = new Bot({ dbPath, model, api: { endpoint: 'mock' }, adapters: [adapter] })
if (mode === 'boot') {
  await bot.recover({ poll: false })
  if (bot.agents.list('t')[0]?.state === 'waiting')
    await bot.post({ id: 'answer', thread: 't', text: '/tell R1 main' })
  await bot.board.drain()
  await Promise.all(bot.queue.values())
  bot.db.close()
} else if (mode === 'question') {
  bot.agents.wake = () => {}
  bot.agents.start('t', 'origin', '1', { goal: 'probe' })
  await bot.board.drain()
  die()
} else if (mode === 'result') {
  bot.agents.wake = die
  bot.agents.start('t', 'origin', '1', { goal: 'probe' })
  await bot.board.drain()
} else {
  if (mode === 'wait') {
    const wait = bot.agents.wait.bind(bot.agents)
    bot.agents.wait = (...args) => {
      wait(...args)
      die()
    }
  }
  if (mode === 'answer') bot.complete = die
  await bot.post({ id: 'one', thread: 't', text: 'request' })
}
