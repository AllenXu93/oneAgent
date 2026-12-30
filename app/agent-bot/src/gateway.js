import { check, Rejected } from './errors.js'
export { check, Rejected, UserError } from './errors.js'
import { fleet } from './fleet.js'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { createHash } from 'node:crypto'
import { open } from 'node:fs/promises'
import { constants } from 'node:fs'
import { isAbsolute } from 'node:path'

export const hash = value => createHash('sha256').update(value).digest('hex')
export function makeGateway({ url, token, targets = {}, docs = {}, searchKey, http = fetch, localMachine, binary }) {
  if (binary || localMachine) check(localMachine && binary && isAbsolute(binary), '本机快照需要机器名和绝对路径')
  const base = new URL(url)
  check(base.protocol === 'https:' || (base.protocol === 'http:' &&
    ['localhost', '127.0.0.1', '[::1]'].includes(base.hostname)), '远程 Gateway 必须使用 HTTPS')
  check(!base.username && !base.password && !base.search && !base.hash && token, '请检查 Gateway 地址和令牌')
  const entries = Object.entries(targets)
  check(entries.every(([name, t]) =>
    /^[\w.-]+$/.test(name) && typeof t?.machine === 'string' && /^[^/\s]+$/.test(t.machine) &&
    /^[\w-]+$/.test(t.engine || '') && typeof t.cwd === 'string' && isAbsolute(t.cwd)), '请配置目标别名及 machine、engine、绝对路径 cwd')
  const endpoint = base.href.replace(/\/$/, '') + '/v1'
  async function request(path, body) {
    const r = await http(endpoint + path, {
      method: body ? 'POST' : 'GET', redirect: 'error',
      headers: { authorization: 'Bearer ' + token, 'content-type': 'application/json' },
      signal: AbortSignal.timeout(body ? 65000 : 12000),
      body: body && JSON.stringify(body)
    })
    if (body && [400, 401, 403].includes(r.status)) throw new Rejected('Gateway HTTP ' + r.status)
    check(r.ok, 'Gateway HTTP ' + r.status)
    return r.json()
  }
  const refOf = row => [row.machine, row.engine, row.native_id].join(':')
  const pathFor = ref => '/sessions/' + encodeURIComponent(ref)
  function normalize(plan, result) {
    const { machine, engine, ref, kind } = plan
    const valid = value => typeof value === 'string' && /^[^/:\s]{1,256}$/.test(value)
    check(result && (!result.engine || result.engine === engine) && (result.id || result.turn_id || result.native_id) &&
      [result.id, result.turn_id, result.native_id].every(x => !x || valid(x)), '缺少有效接单回执')
    const native = result.native_id ? refOf({ machine, engine, native_id: result.native_id }) : null
    check(!ref || !native || ref === native, '回执指向其他会话')
    return { managed: result.id || null, turn: result.turn_id || null, mode: result.mode || kind, ref: ref || native }
  }
  return {
    endpoint, localMachine, scope: hash(token), targets: entries.map(([name, { machine, engine, cwd }]) => ({ name, machine, engine, cwd })),
    documents: Object.keys(docs), ...fleet(request, targets),
    async doc(name) {
      check(Object.hasOwn(docs, name) && isAbsolute(docs[name]), '只允许读取已配置文档')
      const fd = await open(docs[name], constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK)
      try {
        check((await fd.stat()).isFile(), '只支持普通文件')
        const buffer = Buffer.alloc(12000)
        const { bytesRead } = await fd.read(buffer)
        return buffer.toString('utf8', 0, bytesRead)
      } finally { await fd.close() }
    },
    async search(q) {
      check(searchKey && q && q.length <= 400, '请设置 BRAVE_API_KEY 并提供 1–400 字符查询词')
      const params = new URLSearchParams({ q, count: 5 })
      const r = await http('https://api.search.brave.com/res/v1/web/search?' + params, {
        headers: { 'X-Subscription-Token': searchKey }, redirect: 'error', signal: AbortSignal.timeout(12000)
      })
      check(r.ok, '搜索 HTTP ' + r.status)
      return ((await r.json()).web?.results || []).slice(0, 5)
        .map(({ title, url, description }) => ({ title, url, description }))
    },
    async dispatch(plan, request_id) {
      const { machine, engine, cwd, ref, text } = plan
      const { result } = ref
        ? await request(pathFor(ref) + '/messages', { text, queue: true, request_id })
        : await request('/sessions', { machine, engine, cwd, prompt: text, request_id })
      return normalize(plan, result)
    },
    async receipt(plan, id) {
      const { machine, engine, ref } = plan
      const key = encodeURIComponent(id)
      const data = await request(ref ? pathFor(ref) + '/messages/' + key
        : '/run-receipts/' + key + '?' + new URLSearchParams({ machine, engine }))
      if (data.state === 'accepted') return { state: 'accepted', receipt: normalize(plan, data.result) }
      return { state: data.state === 'rejected' ? 'rejected' : 'unknown' }
    },
    async snapshot(plan, { managed, turn }) {
      if (!binary || localMachine !== plan.machine || !/^[a-f0-9]{24}$/.test(managed) ||
          !turn || !/^[a-zA-Z0-9_.][a-zA-Z0-9_.-]{0,255}$/.test(turn)) return
      const { stdout } = await promisify(execFile)(binary,
        ['session', 'watch', '--snapshot', '--turn', turn, '--json', managed],
        { timeout: 5000, maxBuffer: 16384, env: { HOME: process.env.HOME, PATH: process.env.PATH,
          ONEAGENT_STATE_DIR: process.env.ONEAGENT_STATE_DIR } })
      const data = JSON.parse(stdout)
      check(data.target === managed && data.turn_id === turn, '本机轮次不一致')
      return data
    },
    completions: after => request('/notifications/completions?after=' + after + '&limit=100')
  }
}
