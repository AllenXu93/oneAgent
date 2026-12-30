import { excerpt as dailyExcerpt } from '../../src/excerpt.js'
import { readSession } from './cli.js'
import { check } from '../../src/errors.js'
import { today, zone, localTime, observedStatus } from '../../src/fleet.js'

// Machine names can contain colons. Never infer a native identity from a
// title, cwd, managed alias, or another session's latest turn.
export function identity(ref) {
  const m = typeof ref === 'string' && /^([^-\s/][^\s/]*):([\w-]+):([^/:\s]+)$/.exec(ref)
  check(m && ref.length <= 512, '请指定完整机器:引擎:会话引用')
  return { ref, machine: m[1], engine: m[2], native_id: m[3] }
}
export function targets(value) {
  const rows =
    typeof value === 'string'
      ? value
          .trim()
          .split(/[\s,，]+/)
          .map((s) => {
            const [ref, turn, ...extra] = s.split('#')
            check(!extra.length && turn !== '', '请用 REF 或 REF#TURN')
            return { ref, turn }
          })
      : value
  check(Array.isArray(rows) && rows.length && rows.length <= 12, '请指定 1–12 个会话')
  const unique = new Map()
  for (const { ref, turn } of rows) {
    identity(ref)
    check(!turn || /^[\w.@-]{1,256}$/.test(turn), '无效轮次')
    unique.set(JSON.stringify([ref, turn || null]), { ref, turn: turn || null })
  }
  return [...unique.values()]
}
export async function parallel(items, fn, limit = 4) {
  let cursor = 0
  const out = []
  async function next() {
    while (cursor < items.length) {
      const i = cursor++
      out[i] = await fn(items[i], i)
    }
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, next))
  return out
}
function date(value) {
  const day = !value || value === 'today' || value === '今天' ? today() : value
  check(
    /^\d{4}-\d\d-\d\d$/.test(day) &&
      Number.isFinite(Date.parse(day)) &&
      new Date(day).toISOString().startsWith(day),
    '日期无效',
  )
  return day
}
function stamp(value) {
  if (typeof value !== 'string' || !/^\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d/.test(value)) return null
  try {
    date(value.slice(0, 10))
  } catch {
    return null
  }
  return localTime(value)
}
const keyOf = (row) => [row.machine, row.engine, row.native_id].join(':')
const timeFields = (row) => ({ started: stamp(row.started_at), updated: stamp(row.updated_at) })
const onlineOf = (machines, machine) => machines.find((m) => m.machine === machine)?.online ?? null
const turnOf = (row) => row.turn_id || row.current_turn_id || row.turn || null
const blocked = (row) =>
  ['blocked', 'input_required'].includes(row.status) ||
  (row.incomplete_reason || row.reason) === 'input_required'

// Keep closing conditions (e.g. a rollback or an unsent draft) when
// compressing a daily message, even if a second compact pass follows.
export { dailyExcerpt }

// Reserve the request boundaries and last answer even when a sequence of
// follow-up questions fills the tail. Fill remaining places newest first.
function dailySample(entries, prompts, latestReply) {
  const keep = new Set([prompts[0], prompts.at(-1), latestReply].filter(Boolean))
  for (let i = entries.length - 1; i >= 0 && keep.size < 6; i--) keep.add(entries[i])
  return entries.filter((entry) => keep.has(entry))
}

// Work from the day's full timeline before the six-message sample is made.
// The summary already carries both requests and the latest assistant reply.
function highlights(entries, prompts, latestReply) {
  const excerpt = (m) => dailyExcerpt(m.text.trim().replace(/\s+/gu, ' '), 180)
  const seen = new Set([prompts[0], prompts.at(-1), latestReply].filter(Boolean).map(excerpt))
  const candidates = []
  for (let i = entries.length - 1; i >= 0; i--) {
    const m = entries[i]
    if (m.role !== 'assistant') continue
    const text = excerpt(m)
    if (!text || seen.has(text)) continue
    seen.add(text)
    // Distinct adjacent pairs favor detailed reports over repetitive output,
    // without inferring success or failure from the language of the message.
    const pairs = new Set()
    for (let j = 1; j < text.length; j++) pairs.add(text.slice(j - 1, j + 1))
    candidates.push({ i, text, score: pairs.size })
  }
  if (!candidates.length) return []
  // Keep a recent handoff even if it is a short correction. Prefer the
  // last reply before a new request, then fill by detail, newest on ties.
  const handoff = candidates.find(({ i }) => entries[i + 1]?.role === 'user') || candidates[0]
  const selected = [
    handoff,
    ...candidates
      .filter((c) => c !== handoff)
      .sort((a, b) => b.score - a.score)
      .slice(0, 2),
  ]
  return selected
    .sort((a, b) => a.i - b.i)
    .map(({ i, text }) => {
      const { ts, role, turn } = entries[i]
      return { ts, role, text, turn }
    })
}

export function automaticPrompts(prompts, ref, workspace) {
  let automation
  if (prompts.length && ref.includes(':codex:')) {
    const review = (m) =>
      m.text.startsWith('The following is the Codex agent history whose request action you are assessing.') ||
      m.text.startsWith('The following is the Codex agent history added since your last approval assessment.')
    // An approval can be split into numbered chunks by the client.
    if (
      prompts.some(review) &&
      prompts.every(
        (m) =>
          review(m) ||
          (m.text.startsWith('\n[') &&
            (m.text.includes('] assistant: ') || m.text.includes('] tool ') || m.text.includes('] user: '))),
      )
    )
      automation = 'approval'
    else if (prompts.every((m) => m.text.startsWith('This is a private memory review of the most recent ')))
      automation = 'memory'
    else if (
      workspace?.split('/').at(-1)?.startsWith('oneagent-codex-probe-') &&
      prompts.every((m) => m.text.trim() === 'Answer OK.')
    )
      automation = 'probe'
  }
  return automation
}

// In-memory only. The priority pass can restore one longer excerpt for each
// selected result without serializing every transcript or another API read.
export const finalEvidence = Symbol('finalEvidence')
function evidence(data, ref, day, turn, workspace) {
  let finalTime = -Infinity,
    finalText

  check(data.ref === ref && Array.isArray(data.messages), '记录归属不明')
  const seen = new Set(),
    entries = []
  let missingTime = 0,
    missingTurn = 0,
    clipped = false
  for (const m of data.messages) {
    const role = m.role || m.type
    if (!['user', 'assistant'].includes(role) || !m.text) continue
    const t = m.turn_id || m.turn || null
    if (turn && t && t !== turn) continue
    const ts = stamp(m.ts)
    if (!ts) {
      missingTime++
      if (day) continue
    }
    if (day && !ts.startsWith(day)) continue
    if (!t) {
      missingTurn++
      if (turn) continue
    }
    const key = JSON.stringify([t, m.id || m.seq || [role, m.ts, m.text]])
    if (seen.has(key)) continue
    seen.add(key)
    const text = String(m.text)
    if (day && role === 'assistant' && Date.parse(m.ts) >= finalTime) {
      finalTime = Date.parse(m.ts)
      finalText = dailyExcerpt(text, 1400)
    }
    clipped ||= !!m.clipped || text.length > 360
    entries.push({
      at: ts ? Date.parse(m.ts) : -Infinity,
      role,
      ts,
      turn: t,
      text: day ? dailyExcerpt(text, 360) : text.slice(0, 360),
      cite: ref + (t ? '#' + t : '') + ' @ ' + (ts || '时间未知'),
    })
  }
  // Keep fractional seconds and UTC offsets for ordering, including DST folds.
  entries.sort((a, b) => a.at - b.at)
  // Match machine-generated envelopes only. Never classify a conversation
  // by title alone, and preserve any thread containing a human request.
  const prompts = entries.filter((m) => m.role === 'user')
  const automation = day ? automaticPrompts(prompts, data.ref, workspace) : undefined
  const latestReply = entries.findLast((m) => m.role === 'assistant')
  const sample =
    entries.length > 6 && day
      ? dailySample(entries, prompts, latestReply)
      : entries.length > 6
        ? [entries[0], ...entries.slice(-5)]
        : entries
  return {
    messages: sample.map(({ at, ...message }) => message),
    ...(day && {
      [finalEvidence]: finalText,
      firstRequestAt: prompts[0]?.ts ?? null,
      ...(prompts.length > 2 &&
        !automation && { middleRequest: dailyExcerpt(prompts[Math.floor(prompts.length / 2)].text, 96) }),
      latestRequestAt: prompts.at(-1)?.ts ?? null,
      highlights: automation ? [] : highlights(entries, prompts, latestReply),
    }),
    ...(automation && { automation }),
    count: entries.length,
    missingTime,
    missingTurn,
    partial: !!(data.partial || missingTime || missingTurn || clipped || entries.length > sample.length),
  }
}

export class Progress {
  constructor(api) {
    this.api = api
    this.reader = api.skill || api
    this.datedEvidence = new Map()
  }
  async machines() {
    try {
      return (await this.reader.machines()) || []
    } catch {
      return []
    }
  }
  async transcript(ref, day, turn, workspace) {
    if (this.api.transcript && (!this.api.skill || (day && this.api.activityCatalogue)))
      return evidence(await this.api.transcript(ref), ref, day, turn, workspace)
    let data = await readSession(this.api, ref, turn)
    check(data.ref === ref, '引用不匹配')
    // fleet read samples the opening and tail. Only fill the gap using the
    // host's scoped read-only transcript, never another session's last reply.
    if (this.api.transcript && (data.partial || data.total > data.messages.length)) {
      try {
        data = await this.api.transcript(ref)
      } catch {
        data = { ...data, partial: true }
      }
    }
    return evidence(data, ref, day, turn, workspace)
  }
  async metadata(id) {
    if (this.api.session) return this.api.session(id.ref)
    const page = await this.reader.sessions({
      query: id.ref,
      machine: id.machine,
      engine: id.engine,
      limit: 50,
    })
    const row = page.sessions.find((r) => r.ref === id.ref)
    check(row, '无法核实会话')
    return { ...id, ...row }
  }
  async status(selection) {
    const list = targets(selection)
    const machines = await this.machines()
    const sessions = await parallel(list, async ({ ref, turn }) => {
      const id = identity(ref)
      const base = { ...id, turn, online: onlineOf(machines, id.machine) }
      try {
        const metadata = await this.metadata(id)
        const row = { ...metadata, status: observedStatus(metadata) }
        check(keyOf(row) === ref, '身份不匹配')
        const exact = !turn || turn === turnOf(row)
        const result = {
          ...base,
          ...timeFields(row),
          workspace: row.cwd,
          sessionState: row.status,
          state: exact ? (blocked(row) ? 'input_required' : row.status || 'unknown') : 'unknown',
          turn: turn || turnOf(row),
        }
        try {
          return { ...result, ...(await this.transcript(ref, null, result.turn)) }
        } catch {
          return { ...result, partial: true, error: '消息不可用' }
        }
      } catch {
        return { ...base, state: 'unknown', partial: true, error: '无法核实会话' }
      }
    })
    return {
      timezone: zone,
      sessions,
      partial: sessions.some((s) => s.online !== true || s.partial || s.state === 'unknown'),
      notice: 'completed 仅指运行状态。离线或心跳未知时只能报告最近记录。',
    }
  }
  async catalogue({ day, machine, engine, workspace }, progress) {
    const issues = new Set(),
      rows = new Map()
    const machines = await this.machines()
    const offline = machines
      .filter((m) => (!machine || machine === m.machine) && m.online !== true)
      .map((m) => m.machine)
    if (!machines.length || (machine && !machines.some((m) => m.machine === machine)))
      issues.add('心跳数据不全')
    if (offline.length) issues.add('离线机器仅有历史记录')
    // Neither creation nor last update is an event-time filter. Traverse both
    // catalogues; an old session can have messages on the requested day.
    for (const archived of [false, true]) {
      let pos = 0
      for (let page = 0; page < 20; page++) {
        progress('正在读取' + (archived ? '归档' : '活动') + '会话列表 · 第 ' + (page + 1) + ' 页')
        let data
        try {
          const params = {
            machine,
            engine,
            archived,
            offset: pos,
            limit: 50,
            cwd: workspace,
          }
          if (this.api.skill?.activityCatalogue) {
            data = await this.api.skill.activityCatalogue({ ...params, day }, this.api.activityCatalogue)
          } else data = await (this.api.activityCatalogue || this.reader.sessions.bind(this.reader))(params)
        } catch {
          issues.add('列表读取失败')
          break
        }
        if (!Array.isArray(data.sessions)) {
          issues.add('列表不完整')
          break
        }
        for (const row of data.sessions) {
          let id
          try {
            id = identity(row.ref)
          } catch {
            issues.add('缺少精确会话引用')
            continue
          }
          if ((machine && machine !== id.machine) || (engine && engine !== id.engine)) continue
          if ((row.machine && row.machine !== id.machine) || (row.engine && row.engine !== id.engine)) {
            issues.add('列表身份冲突')
            continue
          }
          if (workspace && (!row.cwd || row.cwdTruncated)) {
            issues.add('目录未知或被截断')
            continue
          }
          if (workspace && row.cwd !== workspace) continue
          if (!rows.has(row.ref))
            rows.set(row.ref, {
              ...id,
              ...timeFields(row),
              workspace: row.cwd,
              title: row.title?.slice(0, 80),
              archived,
              subagent: row.subagent,
              sessionState: observedStatus(row),
            })
        }
        if (data.partial) issues.add('列表有缺口')
        if (data.next == null) {
          if (data.total > pos + data.sessions.length) issues.add('缺少下一页')
          break
        }
        if (!Number.isSafeInteger(data.next) || data.next <= pos || page === 19) {
          issues.add('列表分页中断')
          break
        }
        pos = data.next
      }
    }
    const all = [...rows.values()].sort(
      (a, b) => (b.updated || '').localeCompare(a.updated || '') || a.ref.localeCompare(b.ref),
    )
    return { all, issues, machines, offline }
  }
  async activity(
    { day, workspace, machine, engine, offset = 0 } = {},
    { cache, progress = () => {}, summary = false } = {},
  ) {
    day = date(day)
    check(!workspace || /^\/[^\0]*$/.test(workspace), '请使用完整 workspace 绝对路径')
    offset = Number(offset)
    check(Number.isSafeInteger(offset) && offset >= 0, '分页位置无效')
    // One stable catalogue for all pages of a single model turn.
    const key = JSON.stringify([day, machine, engine, workspace])
    let catalogue = cache?.get(key)
    if (!catalogue) {
      catalogue = await this.catalogue({ day, machine, engine, workspace }, progress)
      cache?.set(key, catalogue)
    }
    const { machines, offline } = catalogue
    // Only use the lifetime interval to prune candidates. An old conversation
    // updated later may still have messages on this date. Keep uncertain rows.
    const all = catalogue.all
      .filter((r) => !summary || !r.subagent)
      .filter(
        ({ started, updated }) =>
          !started ||
          !updated ||
          started > updated ||
          (started.slice(0, 10) <= day && updated.slice(0, 10) >= day),
      )
    const issues = new Set(catalogue.issues)
    let checked = 0
    progress('正在核对消息时间 · 从第 ' + (offset + 1) + ' 个候选开始')
    const bulk = summary && this.api.activityCatalogue && this.api.transcript
    const page = all.slice(offset, offset + (bulk ? 144 : 12))
    const until = Date.now() + 35000
    const scanned = await parallel(
      page,
      async (row) => {
        if (bulk && Date.now() >= until) return null
        const online = onlineOf(machines, row.machine)
        if (online !== true) issues.add('部分心跳未确认')
        try {
          // Only reuse a closed day's evidence for the same source revision.
          // Read the catalogue and user interests afresh on every request.
          const cacheable = bulk && day < today() && row.sessionState === 'completed' && row.updated
          const revision = cacheable && JSON.stringify([row.ref, day, row.workspace, row.updated])
          const entry = revision && this.datedEvidence.get(revision)
          let data = entry && entry.until > Date.now() ? entry.data : undefined
          if (!data) {
            data = await this.transcript(row.ref, day, undefined, row.workspace)
            if (revision && data.count && !data.missingTime && !data.missingTurn) {
              this.datedEvidence.set(revision, { data, until: Date.now() + 300000 })
              if (this.datedEvidence.size > 160)
                this.datedEvidence.delete(this.datedEvidence.keys().next().value)
            }
          }
          if (data.missingTime) issues.add('部分消息没有时间，未计入')
          if (data.partial && data.count === 0) issues.add('部分会话缺少可用消息')
          const { title, ...fields } = row
          const { [finalEvidence]: longer, ...sample } = data
          return {
            ...fields,
            ...(summary && !data.automation && { title, [finalEvidence]: longer }),
            online,
            ...sample,
          }
        } catch {
          issues.add('部分会话读取失败')
          return { ...row, online, partial: true, count: 0, error: '不可读取' }
        } finally {
          progress('正在核对消息时间 · 已查 ' + (offset + ++checked) + ' / ' + all.length + ' 个候选')
        }
      },
      bulk ? 8 : 4,
    )
    const rows = scanned.filter(Boolean)
    const next = offset + rows.length < all.length ? offset + rows.length : null
    return {
      day,
      timezone: zone,
      workspace,
      machine,
      engine,
      basis: 'message.ts',
      offline,
      offset,
      next,
      candidates: all.length,
      scanned: rows.length,
      partial: !!issues.size || next !== null || offset > 0,
      issues: [...issues],
      sessions: rows.filter((r) => r.count),
      gaps: rows.filter((r) => !r.count && r.partial).map((r) => r.ref),
      notice:
        '按本地消息时间核对，起止时间仅筛候选。next 为下一页数字位置，null 表示候选扫描结束。节选不代表完整内容。区分用户要求、助理报告与已核验结果。completed 不证明业务完成。',
    }
  }
}
