// Display pages and live event checkpoints have independent cursors. Only
// complete ordered pages may own history. A legacy preview never replaces text.
export interface StepGroup {
  from: number
  to: number
  tools: number
  thinking: number
  kinds?: Record<string, number>
  failed?: number
  pending?: number
  duration_ms?: number
  computer_title?: string
}

export function stepLabel(group: StepGroup, interaction?: string) {
  const labels = []
  const computer = group.kinds?.computer ?? 0
  if (interaction) {
    labels.push(interaction)
    if (group.tools) labels.push(group.tools + ' 个工具')
  } else if (computer) {
    const commands = group.kinds?.shell ?? 0
    labels.push((group.pending ? '正在执行 · ' : '') + computer + ' 次电脑操作')
    if (commands) labels.push(commands + ' 条命令')
    if (group.tools > computer + commands) labels.push((group.tools - computer - commands) + ' 个其他工具')
  } else if (!group.tools && group.computer_title) {
    labels.push(group.computer_title)
  } else if (group.tools) {
    const count = group.kinds?.shell === group.tools ? group.tools + ' 条命令' : group.tools + ' 个工具'
    labels.push((group.pending ? '正在执行 ' : '已运行 ') + count)
  }
  if (group.thinking) labels.push(group.thinking + ' 段思考')
  if (group.failed) labels.push(group.failed + ' 次失败')
  if (group.duration_ms) labels.push((group.duration_ms / 1000).toFixed(1) + ' 秒')
  return labels.join(' · ')
}

type Part = { type: 'text'; text?: string } | {
  type: 'image'; attachment_id?: string; status?: 'ready' | 'missing' | 'unavailable' | 'pending'; version?: string
}
type Watch = { session: string; turn?: string; status: string; error?: string }
export interface SummaryBlock {
  kind: string
  ts: string
  message_id?: string
  text?: string
  parts?: Part[]
  files?: string[]
  user_display?: { text: string; parts?: Part[]; files?: string[]; watch?: Watch }
  steps?: StepGroup
  watch?: Watch
  error?: string
  error_kind?: string
  action_kind?: string
  action?: { id: string }
}
export interface SummaryRow {
  key: string
  id?: string
  order: number
  started_at?: string
  finished_at?: string
  blocks?: SummaryBlock[]
  scheduled?: { name: string; prompt?: string; quiet?: boolean }
}
export interface SummaryPage {
  ordered?: boolean
  turns?: SummaryRow[]
  next_cursor: number
  previous_cursor?: number
}
export interface SummaryHistory {
  rows: SummaryRow[]; before: number; next: number
}

export function summaryQuery(before = 0) {
  return 'view=summary&ordered=true&include_replies=true&tail=20' + (before ? '&before=' + before : '')
}

export function mergeSummary(history: SummaryHistory | undefined, page: SummaryPage, before = 0): SummaryHistory {
  if (!page.ordered) throw new Error('网关未提供完整会话')
  const next = page.next_cursor
  const earlier = page.previous_cursor ?? 0
  const rows = page.turns ?? []
  if (history && before) {
    if (history.before !== before) return history
    if (earlier === before) throw new Error('历史分页位置无效')
    const keys = new Set(history.rows.map(row => row.key))
    return { ...history, rows: [...rows.filter(row => !keys.has(row.key)), ...history.rows], before: earlier }
  }
  if (!history || !rows.length) return { rows, next, before: earlier }
  const old = new Map(history.rows.map(row => [row.key, row]))
  const fresh = rows.map(row => {
    const prior = old.get(row.key)
    return prior && JSON.stringify(row) === JSON.stringify(prior) ? prior : row
  })
  const start = earlier ? history.rows.findIndex(row => row.key === fresh[0].key && row.order === fresh[0].order) : -1
  if (start > 0) return { rows: [...history.rows.slice(0, start), ...fresh], before: history.before, next }
  // A single oversized turn may consume the entire refreshed page.
  const previous = history.rows.at(-1)
  if (start < 0 && earlier && previous && next > history.next && fresh[0].order === previous.order + 1) {
    return { rows: [...history.rows, ...fresh], before: history.before, next }
  }
  return { rows: fresh, next, before: earlier }
}

export interface Message {
  type: string; ts: string; message_id?: string; turn_id?: string; turn_order?: number
  turn_started_at?: string; text?: string; parts?: Part[]; kind?: string; summary?: string
  steps?: StepGroup; turn_key?: string; user_display?: SummaryBlock['user_display']; error_kind?: string
  input?: unknown; call_id?: string
}
const cache = new WeakMap<SummaryRow, Message[]>()
function messages(row: SummaryRow): Message[] {
  const cached = cache.get(row)
  if (cached) return cached
  const common = { turn_id: row.id || row.key, turn_order: row.order, turn_key: row.key, turn_started_at: row.started_at }
  const result: Message[] = []
  if (row.scheduled) result.push({ ...common, type: 'notice', kind: 'scheduled_task', summary: row.scheduled.name,
    text: row.scheduled.prompt, ts: row.started_at ?? '' })
  for (const block of row.blocks ?? []) {
    let display = block.user_display
    if (block.watch) display = { text: '', watch: block.watch }
    if (block.files?.length) display = { text: block.text ?? '', parts: block.parts, ...display,
      files: [...new Set([...(display?.files ?? []), ...block.files])] }
    const type = block.watch ? 'user' : ['compact', 'writer_wait'].includes(block.kind) ? 'notice' : block.kind
    const kind = block.action_kind ?? (block.kind === 'writer_wait' ? 'writer_busy' :
      type === 'assistant' && row.scheduled?.quiet ? 'scheduled_no_update' : undefined)
    result.push({ ...common, type, kind, ts: block.ts, message_id: block.message_id, text: block.error || block.text,
      parts: block.parts, user_display: display, steps: block.steps, error_kind: block.error_kind,
      call_id: block.action?.id, input: block.action })
  }
  cache.set(row, result)
  return result
}

// A live tail may begin inside a long turn. Join at a formal message ID,
// never at matching text. Once settled the entire ordered page wins.
export function conversationEvents<T extends Message>(history: SummaryHistory | undefined, live: T[], cursor: number, running: boolean): (Message | T)[] {
  if (!history) return live
  const last = history.rows.at(-1)
  if (!last) return cursor > history.next || running ? live : []
  if (cursor < history.next || (!running && cursor === history.next)) return history.rows.flatMap(messages)
  const tail = live.filter(e => (last.id && e.turn_id === last.id) || e.turn_id === last.key)
  const newer = live.filter(e => (e.turn_order ?? 0) > last.order)
  if (!tail.length || (newer.length && cursor === history.next)) return [...history.rows.flatMap(messages), ...newer]
  const known = messages(last)
  // Starting another turn should not unfold the preceding turn's tools.
  // Only overlay that turn if its final message has not yet been folded.
  if (newer.length) {
    const folded = new Set(known.map(e => e.message_id).filter(Boolean))
    const advanced = tail.some(e => ['user', 'assistant', 'error'].includes(e.type) && !folded.has(e.message_id))
    if (!advanced) return [...history.rows.flatMap(messages), ...newer]
  }
  const ids = new Set(tail.map(e => e.message_id).filter(Boolean))
  let cut = known.findIndex(e => e.message_id && ids.has(e.message_id))
  if (cut < 0) cut = tail.some(e => e.type === 'user' && e.kind !== 'steer' && !e.message_id) ? 0 : known.length
  return [...history.rows.slice(0, -1).flatMap(messages), ...known.slice(0, cut), ...tail, ...newer]
}
