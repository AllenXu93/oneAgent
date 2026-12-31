import { AsyncLocalStorage } from 'node:async_hooks'
import { request } from 'node:http'
import { fleet } from './fleet.js'
import { check, UserError } from './errors.js'

// The shared Node process never changes cwd. Capture the owner of each turn,
// including resumed workers, timer queries and watch probes, across awaits.
export function daemonAPI(socketPath) {
  const scope = new AsyncLocalStorage()
  let engine
  function post(path, data) {
    return new Promise((resolve, reject) => {
      const failure = () => reject(new UserError('本机查询失败，请检查工作目录和会话访问范围'))
      const req = request({ socketPath, method: 'POST', path, signal: AbortSignal.timeout(30000) }, res => {
        if (res.statusCode !== 200) { res.resume(); return failure() }
        const chunks = []
        let size = 0
        res.on('error', failure)
        res.on('data', chunk => {
          size += chunk.length
          if (size > 32 * 1024 * 1024) { res.destroy(); failure() }
          else chunks.push(chunk)
        })
        res.on('end', () => {
          try { resolve(JSON.parse(Buffer.concat(chunks))) } catch { failure() }
        })
      })
      req.on('error', failure)
      req.end(JSON.stringify(data))
    })
  }
  const reader = fleet(async path => {
    const thread = scope.getStore()
    const binding = thread && engine.sql('SELECT cwd,all_sessions FROM assistant_workspaces WHERE thread=?').get(thread)
    check(binding, '缺少助理工作目录绑定')
    const url = new URL(path, 'http://daemon')
    const [, op, ref, kind] = url.pathname.split('/')
    const result = await post('/fleet/assistant-read', {
      machines: op === 'machines', cwd: binding.cwd, all: !!binding.all_sessions, ref: decodeURIComponent(ref || ''),
      events: kind === 'events', tail: Number(url.searchParams.get('tail') || 0),
    })
    if (op === 'machines') return result.map(({ name, online, last_seen }) => ({ machine: name, online, last_seen }))
    return result
  }, {})
  return {
    ...reader, endpoint: 'oneagent:local', scope: 'local', targets: [], documents: [],
    attach(bot) { engine = bot.engine },
    inThread: (thread, action) => scope.run(thread, action),
    completions: after => post('/fleet/turn-completions', { after, limit: 100, canonical: true }),
  }
}
