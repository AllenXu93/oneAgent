import type { Message, StepGroup } from '../../../../shared/conversation-summary.ts'
import type { PromptDisplay, SessionWatch, TranscriptEvent } from './api'
import type { MessagePart } from './results'
import { busyMessage, waitingMessage, writerConflict } from './sendFailure.ts'
import { isRunningStatus } from './format.ts'
import { mergeTranscriptEvents, type OlderHistory } from './transcript.ts'

// A transcript is read one turn at a time, the way the desktop does it: a turn
// is one prompt and everything the agent did for it. The messages stay visible;
// consecutive thinking and tools form expandable groups between messages.

type DisplayEvent = TranscriptEvent & Pick<Message, 'steps' | 'turn_key'>
export type ToolStatus = 'ok' | 'failed' | 'pending'

export interface TurnTool {
  callId: string
  name: string
  kind?: string
  summary?: string
  command?: string
  path?: string
  pattern?: string
  oldText?: string
  newText?: string
  input?: unknown
  output?: string
  outputBytes?: number
  status: ToolStatus
}

export type TurnBlockKind = 'steps' | 'watch' | 'user' | 'assistant' | 'thinking' | 'tool' | 'notice' | 'error'

export interface TurnBlock {
  watch?: SessionWatch
  display?: PromptDisplay
  kind: TurnBlockKind
  steps?: StepGroup
  position?: number
  time: string
  text?: string
  parts?: MessagePart[]
  tool?: TurnTool
  computerComplete?: boolean
  waitingForWriter?: boolean
  writerConflict?: boolean
}

export interface Turn {
  scheduled?: { name: string; prompt?: string; quiet?: boolean }
  /** Stable across windows and pushes, so a row keeps its open state. */
  key: string
  id?: string
  /** The events this turn was built from, for reuse across pushes. */
  events: TranscriptEvent[]
  blocks: TurnBlock[]
  running: boolean
  started: string
  finished: string
}

export function turnError(time: string, text: string, kind?: string): TurnBlock {
  return writerConflict(text, kind)
    ? { kind: 'error', time, text: busyMessage, writerConflict: true }
    : { kind: 'error', time, text }
}

function statusOf(text?: string): ToolStatus {
  switch (text) {
    case 'failed':
      return 'failed'
    case 'pending':
      return 'pending'
    default:
      return 'ok'
  }
}

// toolFromUse reads what a CLI's tool_use event canonicalized: the category,
// the one-line summary and the arguments, so no per-CLI table lives here.
function toolFromUse(event: TranscriptEvent): TurnTool {
  return {
    callId: event.call_id ?? '',
    name: event.tool ?? 'tool',
    kind: event.kind,
    summary: event.summary,
    command: event.command,
    path: event.path,
    pattern: event.pattern,
    oldText: event.old_text,
    newText: event.new_text,
    input: event.input,
    status: 'pending',
  }
}

// blockOf turns one stored event into a block. The default view already joined
// a call with its result into a "tool" event; the full view has the two apart,
// and the result fills the call's block by call id.
function blockOf(event: DisplayEvent, tools: Map<string, TurnBlock>): TurnBlock | null {
  const time = event.ts
  switch (event.type) {
    case 'user': {
      const watch = event.user_display?.watch ?? legacyWatch(event.text)
      if (watch) return { kind: 'watch', time, watch }
      if (!event.text?.trim() && !event.parts?.length) return null
      return { kind: 'user', time, text: event.text, parts: event.parts,
        ...(event.position && { position: event.position }), ...(event.user_display && { display: event.user_display }) }
    }

    case 'assistant':
      if (!event.text?.trim() && !event.parts?.length) return null
      return { kind: 'assistant', time, text: event.text, parts: event.parts }

    case 'steps':
      return event.steps ? { kind: 'steps', time, steps: event.steps } : null

    case 'thinking':
      if (!event.text || !event.text.trim()) return null
      return { kind: 'thinking', time, text: event.text }

    case 'tool': {
      // An older history page may contain the call and the live window its result.
      const callId = event.call_id
      const pending = callId ? tools.get(callId) : undefined
      if (pending?.tool && pending.tool.status === 'pending' && event.text !== 'pending') {
        pending.tool.status = statusOf(event.text)
        pending.tool.output = event.output
        pending.tool.outputBytes = event.output_bytes
        if (event.parts?.length) pending.parts = event.parts
        return null
      }
      const block: TurnBlock = {
        kind: 'tool',
        time,
        parts: event.parts,
        tool: {
          callId: event.call_id ?? '',
          name: event.tool ?? 'tool',
          kind: event.kind,
          summary: event.summary,
          output: event.output,
          outputBytes: event.output_bytes,
          status: statusOf(event.text),
        },
      }
      if (callId && event.text === 'pending') tools.set(callId, block)
      return block
    }

    case 'tool_use': {
      const block: TurnBlock = { kind: 'tool', time, tool: toolFromUse(event) }
      if (block.tool?.callId) tools.set(block.tool.callId, block)
      return block
    }

    case 'tool_result': {
      const callId = event.call_id ?? ''
      let block = callId ? tools.get(callId) : undefined
      if (block?.tool) {
        block.tool.status = event.is_error ? 'failed' : 'ok'
        block.tool.output = event.output
        block.tool.outputBytes = event.output_bytes
        if (event.parts?.length) block.parts = event.parts
        if (!block.tool.name && event.tool) block.tool.name = event.tool
        return null // the call's own block carries the result
      }
      // The call was on an earlier page, or the CLI gave no call id.
      block = {
        kind: 'tool',
        time,
        parts: event.parts,
        tool: {
          callId,
          name: event.tool ?? 'tool',
          kind: event.kind,
          summary: event.summary,
          output: event.output,
          outputBytes: event.output_bytes,
          status: event.is_error ? 'failed' : 'ok',
        },
      }
      return block
    }

    case 'notice':
      if (event.kind === 'computer_complete') return { kind: 'notice', time, text: event.text, computerComplete: true }
      if (event.kind === 'writer_busy') return { kind: 'notice', time, text: waitingMessage, waitingForWriter: true }
      if (event.kind === 'agent_action' || event.kind === 'agent_action_resolved') return null
    case 'input_request':
      if (!event.text || !event.text.trim()) return null
      return { kind: 'notice', time, text: event.text }

    case 'error':
      if (!event.text && event.error_kind !== 'busy') return null
      return turnError(time, event.text ?? '', event.error_kind)

    case 'usage':
      return null

    default:
      if (!event.text) return null
      return { kind: 'notice', time, text: event.text }
  }
}

// Full tool transcripts intentionally omit display projections. Accept only
// the complete daemon envelope here, including in older cached transcripts.
function legacyWatch(text?: string): SessionWatch | undefined {
  if (!text?.startsWith('[oneAgent session notification]')) return
  const match = /^\[oneAgent session notification\]\r?\nsession: (\S+)\r?\nturn: (\S*)\r?\nstatus: (\S+)(?:\r?\nerror: ([\s\S]*))?$/.exec(text.trim())
  if (match) return { session: match[1], turn: match[2], status: match[3], ...(match[4] && { error: match[4] }) }
}

/** sameEvents reports whether two turns hold the same event objects. */
export function sameEvents(a: TranscriptEvent[], b: TranscriptEvent[]): boolean {
  if (a.length !== b.length) return false
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false
  }
  return true
}

/** live reports whether a session is working on its newest turn. */
export function isLiveStatus(status?: string): boolean {
  return isRunningStatus(status ?? '') || status === 'held'
}

/**
 * buildTurns groups a transcript into turns. `live` is the session's status:
 * only the newest turn is running, so only it keeps its replies visible and
 * its fold at the bottom.
 */
export function buildTurns(events: TranscriptEvent[], live: string): Turn[] {
  const grouped = new Map<string, { order: number; events: TranscriptEvent[] }>()
  let nativeTurn = ''
  const ordered: DisplayEvent[] = mergeTranscriptEvents([], events)
  for (const event of ordered) {
    const synthetic = !event.position && /^c\d+$/.test(event.turn_id ?? '')
    if (synthetic && (!nativeTurn || event.type === 'user' && event.kind !== 'steer' && (event.text?.trim() || event.parts?.length))) {
      nativeTurn = 'native:' + (event.message_id ?? event.ts)
    }
    const key = event.turn_key ?? (synthetic ? nativeTurn : event.turn_id
      ? `id:${event.turn_id}`
      : `n:${event.turn ?? 0}`)
    if (!synthetic) nativeTurn = ''
    let group = grouped.get(key)
    if (!group) {
      group = { order: event.turn_order ?? Infinity, events: [] }
      grouped.set(key, group)
    }
    group.order = Math.min(group.order, event.turn_order ?? Infinity)
    group.events.push(event)
  }

  const entries = [...grouped.entries()]
  const indexed = entries.filter(([, group]) => Number.isFinite(group.order))
    .sort(([, a], [, b]) => a.order - b.order)
  let index = 0
  const groups = entries.map(entry => Number.isFinite(entry[1].order) ? indexed[index++] : entry)
  const turns: Turn[] = []
  for (const [index, [key, group]] of groups.entries()) {
    const list = group.events
    const running = isLiveStatus(live) && index === groups.length - 1
    const tools = new Map<string, TurnBlock>()
    const blocks: TurnBlock[] = []
    let scheduled: Turn['scheduled']
    for (const event of list) {
      if (event.type === 'notice' && event.kind === 'scheduled_task') {
        scheduled = { ...scheduled, name: event.summary || '', prompt: event.text }
        continue
      }
      if (event.type === 'assistant' && (event.kind === 'scheduled_update' || event.kind === 'scheduled_no_update')) {
        scheduled = { ...scheduled, name: scheduled?.name || event.summary || '', quiet: event.kind === 'scheduled_no_update' }
      }
      const block = blockOf(event, tools)
      if (block) blocks.push(block)
    }
    turns.push({
      key,
      ...(key.startsWith('id:') ? { id: key.slice(3) } : {}),
      events: list,
      ...(scheduled && { scheduled }),
      blocks,
      running,
      started: list[0]?.turn_started_at ?? blocks[0]?.time ?? list[0]?.ts ?? '',
      finished: blocks[blocks.length - 1]?.time ?? list[list.length - 1]?.ts ?? '',
    })
  }
  return turns
}

/**
 * Drafts with the latest turn's stable ID can be projected without rebuilding
 * history. A new, unindexed or differently ordered turn needs the full input.
 */
export function projectActiveDrafts(turns: Turn[], drafts: TranscriptEvent[], live: string): Turn[] | undefined {
  const active = turns[turns.length - 1]
  if (!active?.id || !active.running) return undefined
  let order = Infinity
  for (const event of active.events) order = Math.min(order, event.turn_order ?? Infinity)
  const belongsToActive = drafts.every(draft =>
    draft.turn_id === active.id && !draft.position && !draft.message_id &&
    (draft.turn_order === undefined || draft.turn_order === order),
  )
  if (!belongsToActive) return undefined
  const [updated] = buildTurns([...active.events, ...drafts], live)
  return [...turns.slice(0, -1), updated]
}

// Keep every conversation message in order. Only execution details fold.
export function turnParts(turn: Turn): {
  hidden: TurnBlock[]
  visible: Set<TurnBlock>
  final?: TurnBlock
} {
  let final: TurnBlock | undefined
  if (!turn.running) {
    for (let i = turn.blocks.length - 1; i >= 0; i--) {
      if (turn.blocks[i].kind === 'assistant') {
        final = turn.blocks[i]
        break
      }
    }
  }
  const hidden: TurnBlock[] = []
  const visible = new Set<TurnBlock>()
  for (const block of turn.blocks) {
    switch (block.kind) {
      case 'user':
      case 'watch':
      case 'error':
      case 'assistant':
        visible.add(block)
        break
      default:
        hidden.push(block)
    }
  }
  return { hidden, visible, final }
}

// One page counts stored events, including usage and folded tool calls.
// Fill a sparse opening window without scanning an entire long session.
export function needsOlderMessages(turns: Turn[], older: OlderHistory): boolean {
  if (!older.before || (older.pages ?? 0) >= 4) return false
  let messages = 0
  let hasPrompt = false
  for (const turn of turns) {
    for (const block of turnParts(turn).visible) {
      if (block.kind === 'user') hasPrompt = true
      messages++
      if (messages >= 2 && hasPrompt) return false
    }
  }
  return true
}

/**
 * traceAt is where the fold line sits: a running turn keeps it under the work
 * that is still arriving, and a finished one puts it where the work began,
 * above the answer.
 */
export function traceAt(turn: Turn, hidden: TurnBlock[], final?: TurnBlock): number {
  if (turn.running) {
    let at = hidden.length > 0 ? turn.blocks.indexOf(hidden[hidden.length - 1]) + 1 : 0
    if (at === 0) at = turn.blocks.length
    return at
  }
  if (hidden.length > 0) return turn.blocks.indexOf(hidden[0])
  if (final) return turn.blocks.indexOf(final)
  return turn.blocks.length
}

// elapsedLabel reads a duration the way the desktop does, and says nothing
// below a second so a quick turn does not carry a meaningless time.
export function elapsedLabel(started: string, finished: string, running: boolean): string {
  if (!started) return ''
  const start = Date.parse(started)
  let end = Date.parse(finished)
  if (running) end = Date.now()
  if (!Number.isFinite(start) || !Number.isFinite(end) || end < start) return ''
  const total = Math.round((end - start) / 1000)
  if (total < 1) return ''
  if (total < 60) return `${total} 秒`
  const minutes = Math.floor(total / 60)
  const seconds = total % 60
  if (total < 3600) return seconds ? `${minutes} 分钟 ${seconds} 秒` : `${minutes} 分钟`
  const hours = Math.floor(total / 3600)
  const rest = Math.floor((total % 3600) / 60)
  return rest ? `${hours} 小时 ${rest} 分钟` : `${hours} 小时`
}

// oneLine flattens text to a single line for a fold row.
export function oneLine(text: string | undefined, max: number): string {
  if (!text) return ''
  const flat = text.replace(/\s+/g, ' ').trim()
  const chars = Array.from(flat)
  return chars.length <= max ? flat : chars.slice(0, max).join('') + '…'
}
