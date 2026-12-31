import { daemonAPI } from './daemon-api.js'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { loadHarnessConfig } from './harness/extensions.js'
import { assistantSettings } from './assistant-settings.js'
import { serveAssistant, assistant } from './assistant.js'
import { cliSkill } from '../skills/oneagent/cli.js'
import { fileURLToPath } from 'node:url'
import { mkdirSync, existsSync } from 'node:fs'
import { databasePath } from './storage.js'
import { Bot } from './bot.js'
import { hash, makeGateway } from './gateway.js'
import { configuredModel } from './model-file.js'
import { server } from './http.js'

process.umask(0o077)
const env = process.env
const socket = env.BOT_ASSISTANT_SOCKET
if (socket && env.BOT_CONTROL === '1') throw Error('共享助理禁止启用 BOT_CONTROL')
const hosted = socket && env.BOT_DAEMON_SOCKET
if (hosted) process.stdin.on('end', () => process.exit(0)).resume()
if (!hosted && (!env.ONEAGENT_URL || !env.ONEAGENT_TOKEN || (!socket && !env.BOT_SECRET))) {
  console.error('请按 .env.example 设置 ONEAGENT_URL、ONEAGENT_TOKEN 和 BOT_SECRET。离线体验用 npm run demo。')
  process.exit(1)
}
const api = hosted ? daemonAPI(hosted) : makeGateway({
  url: env.ONEAGENT_URL, token: env.ONEAGENT_TOKEN,
  ...(!socket && {
    targets: JSON.parse(env.BOT_TARGETS || '{}'),
    localMachine: env.BOT_LOCAL_MACHINE, binary: env.BOT_ONEAGENT_BIN,
    docs: JSON.parse(env.BOT_DOCS || '{}'), searchKey: env.BRAVE_API_KEY
  })
})
const bundledCLI = fileURLToPath(new URL('../../bin/oneagent', import.meta.url))
const skillPath = socket && import.meta.url.endsWith('/Contents/Resources/assistant/src/main.mjs')
  ? bundledCLI : env.BOT_SKILL_CLI
if (!hosted && skillPath) {
  if (!existsSync(skillPath)) throw new Error('找不到 oneAgent CLI')
  api.skill = cliSkill(skillPath, undefined, hash(env.ONEAGENT_URL.replace(/\/+$/,'') + '\0' + env.ONEAGENT_TOKEN))
}
mkdirSync('data', { recursive: true, mode: 0o700 })
const owner = env.BOT_OWNER || 'personal'
if (socket) mkdirSync('data/assistant', { recursive:true, mode:0o700 })
const dbPath = socket ? 'data/assistant/threads.sqlite' : databasePath('data', api, env)
const harness=hosted ? {} : loadHarnessConfig(env.BOT_HARNESS_CONFIG || join(homedir(),'.config','agent-bot','harness.json'))
const bot = new Bot({ api, dbPath, harness, owner: socket ? 'assistant:' + owner : owner, shared: !!socket, control: env.BOT_CONTROL === '1',
  model: socket ? null : configuredModel(env.BOT_MODEL) })
const settings = socket && assistantSettings(bot, env.BOT_ASSISTANT_NAME, hosted ? null : undefined)
if (hosted) api.attach(bot)
const enabled = !socket && env.BOT_POLL !== '0'
// Shared recovery synchronously queues every pending turn before accepting new ones.
// Slow model calls in one thread must not delay readiness for the other devices.
// Prepare hosted profile tables before replaying a pending turn.
const handler = hosted ? assistant(bot, settings) : undefined
const recovery = bot.recover({ poll: enabled, waitForAnswers:false })
if (!socket) await recovery
else recovery.catch(() => { console.error('助理恢复失败'); process.exit(1) })
let delay = 10000
async function poll() {
  try {
    if (socket) await bot.events.sync()
    else await bot.poll()
    delay = 10000
  } catch {
    console.warn('无法同步轮次通知，请检查 Gateway 及通知存储。')
    delay = Math.min(120000, delay * 2)
  }
  setTimeout(poll, delay).unref()
}
if (enabled) setTimeout(poll, delay).unref()
setInterval(()=>bot.pump(),5000).unref()
const tick = () => {
  try {
    if(!socket) bot.events.deliver()
    bot.events.tick()
  } catch { console.error('助理定时事件检查失败') }
}
console.log('任务库', dbPath)
if (process.send) process.once('disconnect', () => process.exit(0))
if (socket) {
  await serveAssistant(bot, socket, owner, settings, handler)
  void poll()
  console.log('oneAgent 助理已启动', bot.model?.model.id || '仅命令')
  process.send?.('ready')
} else {
  const app = server(bot, env.BOT_SECRET)
  app.listen(Number(env.PORT || 7811), '127.0.0.1', () => {
    console.log('oneAgent bot @ 127.0.0.1:' + app.address().port, bot.control ? '确认后派单' : '只读',
      bot.model?.model.id || '仅命令')
    process.send?.('ready')
  })
}

tick()
setInterval(tick,5000).unref()
