import { check } from './errors.js'

// The CLI and direct Gateway share the same public read contract. Absence of
// offset is significant: offset=0 requests a chronological page.
export function readOptions(input = {}) {
  if (typeof input === 'string') input = { turn: input }
  const out = {}
  if (input.tail != null) {
    check([true, false, 'true', 'false'].includes(input.tail), 'tail 应为 true 或 false')
    if (String(input.tail) === 'true') out.tail = true
  }
  if (input.day) {
    const day = input.day
    check(
      typeof day === 'string' &&
        (day === 'today' ||
          (/^\d{4}-\d\d-\d\d$/.test(day) &&
            Number.isFinite(Date.parse(day)) &&
            new Date(day).toISOString().slice(0, 10) === day)),
      '日期应为 YYYY-MM-DD 或 today',
    )
    out.day = day
  }
  if (input.role) {
    check(['assistant', 'user'].includes(input.role), 'role 只接受 user 或 assistant')
    out.role = input.role
  }
  for (const key of ['query', 'turn']) {
    const value = input[key]
    if (value == null || value === '') continue
    check(
      typeof value === 'string' && value.trim() && !value.includes('\0') && value.length <= 1024,
      '无效的检索条件',
    )
    out[key] = value.trim()
  }
  for (const [key, min, max] of [
    ['offset', 0, Number.MAX_SAFE_INTEGER],
    ['limit', 1, 50],
    ['chars', 80, 6000],
  ]) {
    const value = input[key]
    if (value == null) continue
    check(/^\d+$/.test(String(value)) && Number(value) >= min && Number(value) <= max, '无效的分页或截取长度')
    out[key] = Number(value)
  }
  return out
}

function clip(message, chars, keyword) {
  const text = message.text
  const points = Array.from(text)
  const clipped = points.length > chars
  let start = 0
  if (clipped && keyword) {
    const pos = text.toLowerCase().indexOf(keyword)
    if (pos > 0) {
      const before = Array.from(text.slice(0, pos)).length
      start = Math.min(
        points.length - chars,
        Math.max(0, before - Math.max(0, Math.floor((chars - Array.from(keyword).length) / 2))),
      )
    }
  }
  const turn = message.turn_id ?? message.turn
  return {
    ...message,
    turn,
    turn_id: turn,
    clipped: clipped || !!message.clipped,
    text: clipped ? points.slice(start, start + chars).join('') : text,
  }
}

export function readResult(data, { query, chars = 1200, offset = 0 } = {}) {
  const messages = data.messages.map((m) => clip(m, chars, query?.toLowerCase()))
  const total = data.total ?? data.messageCount
  return {
    ...data,
    total,
    messageCount: total,
    next: data.next ?? null,
    partial:
      !!data.partial ||
      offset > 0 ||
      total == null ||
      total > messages.length ||
      data.next != null ||
      messages.some((m) => m.clipped),
    messages,
  }
}

export function readPage(data, opts, localTime) {
  const { query, turn, offset = 0, limit = 8 } = opts
  const needle = query?.toLowerCase()
  const matches = []
  const day = opts.day === 'today' ? localTime(new Date().toISOString()).slice(0, 10) : opts.day
  let missing = 0
  let index = 0
  for (const e of data.messages) {
    if (!['user', 'assistant'].includes(e.type) || !e.text) continue
    const original = index++
    if ((turn && e.turn_id !== turn) || (opts.role && e.type !== opts.role)) continue
    if (day) {
      const ts = localTime(e.ts)
      if (!ts) {
        missing++
        continue
      }
      if (ts.slice(0, 10) !== day) continue
    }
    if (needle && !e.text.toLowerCase().includes(needle)) continue
    matches.push({ role: e.type, ts: localTime(e.ts), turn_id: e.turn_id, text: e.text, index: original })
  }
  const total = matches.length
  const paged = query || turn || opts.offset != null
  let messages = matches.slice(offset, offset + limit)
  let next = offset + limit < total ? offset + limit : null
  if (opts.tail) {
    const end = Math.max(0, total - offset)
    messages = matches.slice(Math.max(0, end - limit), end)
  } else if (!paged && total > limit) {
    const head = Math.min(2, limit)
    messages = [...matches.slice(0, head), ...matches.slice(total - (limit - head))]
    next = head
  }
  return readResult(
    {
      ...data,
      turn,
      day,
      role: opts.role,
      tail: !!opts.tail,
      basis: 'message.ts',
      missing_time: missing,
      partial: !!data.partial || missing > 0,
      total,
      next,
      messages,
    },
    opts,
  )
}

export function uuidPrefix(query, id) {
  if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(id)) return false
  if (!/^[0-9a-f]{8}[0-9a-f-]{0,28}$/i.test(query)) return false
  return (query.includes('-') ? id : id.replaceAll('-', '')).toLowerCase().startsWith(query.toLowerCase())
}
