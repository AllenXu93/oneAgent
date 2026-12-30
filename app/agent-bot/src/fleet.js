import { isAbsolute } from 'node:path'
import { readOptions, readPage, uuidPrefix } from './session-read.js'
import { check } from './errors.js'

export const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
const formatter = new Intl.DateTimeFormat('sv-SE', { timeZone: zone, dateStyle: 'short', timeStyle: 'medium' })
export function localTime(value) {
  if (!value || !Number.isFinite(Date.parse(value)) || String(value).startsWith('0001-')) return null
  return formatter.format(new Date(value))
}
export const today = () => localTime(new Date().toISOString()).slice(0, 10)
const refOf = row => [row.machine, row.engine, row.native_id].join(':')
const validRef = ref => typeof ref === 'string' && /^[^/\s]+:[\w-]+:[^/:\s]+$/.test(ref)
const sessionPath = ref => '/sessions/' + encodeURIComponent(ref)
const location = ({ machine, engine, cwd }) => ({ machine, engine, cwd })

export const isSubagent = row => Boolean(row.subagent === true || row.parent_thread_id || row.parent || (row.agent_path && row.agent_path !== '/root'))
// Managed status may describe the previous run while a native client
// is still writing a new turn to the same session.
export function observedStatus(row) {
  if (row.status !== 'completed') return row.status
  if (row.state === 'asking') return 'input_required'
  if (row.state === 'open' || row.state === 'running') return 'in_progress'
  if (row.state === 'failed') return 'failed'
  return row.status
}
// The Codex driver sets a native fork point only for a final answer.
// history_ IDs belong to imported turns. Managed turn IDs use the journal.
export function nativeFinals(messages,since,until) {
  return messages.filter(m=>m.type==='assistant' && m.text &&
    m.turn_id?.startsWith('history_') && m.native_message_id?.startsWith('codex-turn:') &&
    Date.parse(m.ts)>since && Date.parse(m.ts)<=until)
}
export async function completionWindow(api,ref,since,turns=[]) {
  const get=async options=>{
    const tr=await api.transcript(ref,options)
    check(tr.ref===ref && Array.isArray(tr.messages),'会话不匹配')
    return tr
  }
  const tail=await get({latest:true,completion:true})
  const missed=turns.some(id=>!tail.messages.some(m=>m.type==='assistant'&&m.text&&m.turn_id===id))
  if(missed || tail.partial && (!tail.messages.some(m=>Date.parse(m.ts)<=since) || !tail.messages.some(m=>m.type==='assistant'&&m.text)))return get()
  return tail
}
function summarize(row) {
  return {
    ref: row.native_id ? refOf(row) : null, managed: row.managed_id, ...location(row),
    ...(isSubagent(row) && {subagent:true}),
    title: row.title?.slice(0, 120), status: row.status, state: row.state, reason: row.incomplete_reason,
    started_at: localTime(row.started_at), updated_at: localTime(row.updated_at), archived: !!row.archived
  }
}

export function fleet(request, aliases) {
  async function session(ref) {
    check(validRef(ref), '请指定 machine:engine:native_id')
    const row = await request(sessionPath(ref))
    check(refOf(row) === ref, 'Gateway 返回的会话与请求不一致')
    return row
  }
  async function machines() {
    return (await request('/machines') || []).map(m => ({ ...m, last_seen_local: localTime(m.last_seen), timezone: zone }))
  }
  async function sessions({ target, machine, engine, day, basis = 'updated', query, archived, offset = 0, limit = 30, cwd, status } = {}) {
    const alias = target && Object.hasOwn(aliases, target) ? aliases[target] : null
    if (alias) ({ machine, engine, cwd } = alias)
    else if (target && target !== '*') machine = target
    check(['started','updated'].includes(basis), '日期字段使用 started 或 updated')
    if (day === 'today' || day === '今天') day = today()
    if (day) check(/^\d{4}-\d\d-\d\d$/.test(day) && Number.isFinite(Date.parse(day)) &&
      new Date(day).toISOString().slice(0, 10) === day, '日期应为 YYYY-MM-DD 或 today')
    offset = Number(offset)
    check(Number.isSafeInteger(offset) && offset >= 0, '无效的分页位置')
    const params = new URLSearchParams({ limit: '0' }) // Gateway uses 0 for all, filter before slicing.
    for (const [name, value] of Object.entries({ machine, engine, cwd })) if (value) params.set(name, value)
    const archive = archived === true || archived === 'true' || archived === 'archived'
    if (archive) params.set('archived', 'true')
    const data = await request('/sessions?' + params)
    const statusMatch=r=>!status || (status==='unfinished'?['in_progress','held','incomplete','failed'].includes(r.status):
      status==='input_required'? r.status===status || r.incomplete_reason===status : r.status===status)
    const matches = (data.sessions || []).filter(r => statusMatch(r) && (!machine || r.machine === machine) &&
      (!engine || r.engine === engine) && (!cwd || r.cwd === cwd) && !!r.archived === archive &&
      (!query || (r.title || '').toLowerCase().includes(query.toLowerCase()) || r.native_id === query || refOf(r) === query || uuidPrefix(query, r.native_id)))
    const dateField = basis + '_at'
    let missing = 0
    const rows = matches.filter(r => {
      if (!day) return true
      const time = localTime(r[dateField])
      if (!time) missing++
      return time?.slice(0, 10) === day
    })
    const counts = {}
    for (const r of rows) counts[r.status || 'unknown'] = (counts[r.status || 'unknown'] || 0) + 1
    const end = offset + limit
    return { timezone: zone, day: day || null, dateField, missing, machine, engine, cwd,
      ...(data.partial || data.has_more || data.next != null ? {partial:true} : {}),
      archived: archive, total: rows.length, counts, offset, next: end < rows.length ? end : null,
      sessions: rows.slice(offset, end).map(summarize) }
  }
  async function transcript(ref, { latest = false, completion = false } = {}) {
    check(validRef(ref), '请使用完整会话引用')
    const data=await request(sessionPath(ref) + '/events?view=chat&' + (completion ? 'tail=80' : latest ? 'tail=8' : 'all=true'))
    check(!data.session || typeof data.session!=='string' || data.session===ref,'事件会话不一致')
    return {ref,partial:!!(data.has_earlier||data.has_more||data.partial),messages:data.events||[]}
  }
  async function read(ref, options) {
    const opts = readOptions(options)
    const row = await session(ref)
    return { ...summarize(row), timezone: zone, ...readPage(await transcript(ref), opts, localTime) }
  }
  async function draft(kind, key, text) {
    check(typeof text === 'string' && text.trim() && text.length <= 6000, '任务正文需为 1–6000 字符')
    check(['run','send'].includes(kind) && typeof key === 'string', '无效的任务类型或目标')
    let dest
    if (kind === 'run' && Object.hasOwn(aliases, key)) dest = aliases[key]
    else if (validRef(key)) {
      dest = await session(key)
      check(!dest.archived && !dest.native_id.startsWith('~oneagent-'), '归档或只读历史不允许派单')
    } else {
      const parts = /^([^/\s]+):([\w-]+):(\/.+|\/)$/.exec(key)
      check(kind === 'run' && parts, '请指定会话 ref、别名或 machine:engine:/绝对目录')
      const [, machine, engine, cwd] = parts
      check((await machines()).some(m => m.machine === machine), 'Gateway 中没有该机器')
      dest = { machine, engine, cwd }
    }
    check(typeof dest.cwd === 'string' && isAbsolute(dest.cwd), '缺少可用工作目录')
    return { kind, target: key, ...location(dest), ref: kind === 'send' ? key : undefined, text }
  }
  return { machines, session, sessions, read, transcript, draft,
    // The gateway already sends the complete catalogue. Do not download it
    // once for every local CLI page during event-time verification.
    activityCatalogue: opts => sessions({ ...opts, limit: Infinity }),
    async list(plan) {
      return (await sessions({ ...location(plan), limit: Infinity })).sessions
    } }
}
