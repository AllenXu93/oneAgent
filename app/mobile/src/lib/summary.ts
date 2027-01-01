import type { MessagePart, TurnResultUpdate } from './results'
import { turnError, type Turn, type TurnBlock, type TurnTool } from './turns.ts'
import { waitingMessage } from './sendFailure.ts'

export interface SummaryRow {
  key: string
  id?: string
  order: number
  user?: string
  user_parts?: MessagePart[]
  images?: MessagePart[]
  reply?: string
  reply_parts?: MessagePart[]
  reply_truncated?: boolean
  reply_message_id?: string
  has_intermediate?: boolean
  tools?: number
  thinking?: number
  notices?: string[]
  started_at?: string
  finished_at?: string
}

export interface SummaryPage {
  turns?: SummaryRow[]
  next_cursor: number
  previous_cursor?: number
  result_summaries?: TurnResultUpdate[]
}

export interface SummaryHistory {
  rows: SummaryRow[]
  before: number
  next: number
}

export interface StoredTurn {
  key: string
  blocks: {
    kind: TurnBlock['kind'] | 'compact' | 'watch' | 'writer_wait'
    ts: string
    message_id?: string
    text?: string
    error?: string
    error_kind?: string
    parts?: MessagePart[]
    tool?: Omit<TurnTool, 'callId'> & {
      call_id: string
      output_parts?: MessagePart[]
      output_bytes?: number
      old_text?: string
      new_text?: string
    }
  }[]
}

// A refreshed head can overlap pages the reader already opened. Keep the
// prefix only when the common turn still occupies the same indexed slot.
export function mergeSummary(history: SummaryHistory | undefined, page: SummaryPage, before = 0): SummaryHistory {
  const rows = page.turns ?? []
  const fresh = { rows, next: page.next_cursor, before: page.previous_cursor ?? 0 }
  if (!history) return fresh
  if (before) {
    if (history.before !== before) return history
    const keys = new Set(history.rows.map(row => row.key))
    return { ...history, rows: [...rows.filter(row => !keys.has(row.key)), ...history.rows], before: fresh.before }
  }
  if (!fresh.before || !rows.length) return fresh
  const overlap = history.rows.findIndex(row => row.key === rows[0].key && row.order === rows[0].order)
  if (overlap <= 0) return fresh
  return { ...fresh, rows: [...history.rows.slice(0, overlap), ...rows], before: history.before }
}

// An older gateway can only return the whole turn. Keep just its final
// answer so scrolling through history never retains tool logs or opens them.
export function completeReply(row: SummaryRow, detail: StoredTurn): SummaryRow {
  const block = detail.blocks?.findLast(b => b.kind === 'assistant')
  const reply = block?.text?.trim() ? block.text
    : block?.parts?.flatMap(p => p.type === 'text' && p.text ? [p.text] : []).join('\n')
  if (detail.key !== row.key || !block || !reply?.trim() ||
    (row.reply_message_id && block.message_id && row.reply_message_id !== block.message_id)) {
    throw new Error('未找到完整回复')
  }
  return { ...row, reply, reply_parts: block.parts, reply_truncated: false }
}

function folded(row: SummaryRow): Turn {
  const started = row.started_at ?? ''
  const finished = row.finished_at ?? ''
  const blocks: TurnBlock[] = []
  if (row.user || row.user_parts?.length) blocks.push({ kind: 'user', time: started, text: row.user, parts: row.user_parts })
  for (const notice of row.notices ?? []) {
    if (notice.startsWith('error: ')) blocks.push(turnError(finished, notice.slice(7)))
    else if (notice === 'writer_wait') blocks.push({ kind: 'notice', time: finished, text: waitingMessage, waitingForWriter: true })
    else blocks.push({ kind: 'notice', text: notice, time: finished })
  }
  if (row.images?.length || row.reply || row.reply_parts?.length) {
    const parts = row.images?.length
      ? [...row.images, ...(row.reply_parts?.length ? row.reply_parts : [{ type: 'text' as const, text: row.reply }])]
      : row.reply_parts
    blocks.push({ kind: 'assistant', text: row.reply, parts, time: finished })
  }
  return { key: row.key, id: row.id, events: [], summary: row, blocks, started, finished, running: false }
}

// Only the live end can extend the summary page. A 200-event watch can also
// contain many older, short turns, or just the end of a single long one.
export function summaryTurns(history: SummaryHistory, live: Turn[], cursor: number): Turn[] {
  const last = history.rows.at(-1)
  const byKey = new Map(live.map(turn => [turn.key, turn]))
  const result = history.rows.map(row => {
    const turn = byKey.get(row.key)
    if (!turn || cursor < history.next || (!turn.running && (row !== last || cursor === history.next))) {
      return folded(row)
    }
    if (turn.blocks.some(block => block.kind === 'user')) return turn
    const summary = folded(row)
    const prompt = summary.blocks.filter(block => block.kind === 'user')
    return { ...turn, started: summary.started, blocks: [...prompt, ...turn.blocks] }
  })
  if (cursor < history.next) return result
  const known = new Set(history.rows.map(row => row.key))
  for (const turn of live) {
    const order = turn.events[0]?.turn_order
    if (!known.has(turn.key) && (!last || (order ? order > last.order : turn.running))) result.push(turn)
  }
  return result
}

export function detailBlocks(detail: StoredTurn): TurnBlock[] {
  return (detail.blocks ?? []).map(({ kind, text, ts, tool, parts, error, error_kind }): TurnBlock => {
    if (kind === 'error') return turnError(ts, error || text || '', error_kind)
    if (kind === 'writer_wait') return { kind: 'notice', time: ts, text: waitingMessage, waitingForWriter: true }
    return {
      kind: kind === 'compact' || kind === 'watch' ? 'notice' : kind,
      time: ts, text: error || text, parts: parts ?? tool?.output_parts,
      tool: tool && { ...tool, callId: tool.call_id, oldText: tool.old_text, newText: tool.new_text, outputBytes: tool.output_bytes },
    }
  })
}
