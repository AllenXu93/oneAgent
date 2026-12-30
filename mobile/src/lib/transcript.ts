import type { StreamWindow, Transcript, TranscriptEvent } from './api'
import type { StreamMessage } from './stream'

const positionOf = (event: TranscriptEvent) => event.position && event.position > 0 ? event.position : undefined

/** Sort indexed records in their own slots, preserving the order of legacy records and drafts. */
function orderEvents(events: TranscriptEvent[]): TranscriptEvent[] {
  const indexed = events.filter(event => positionOf(event) !== undefined)
  if (indexed.length < 2) return events
  indexed.sort((a, b) => a.position! - b.position!)
  let index = 0
  return events.map(event => positionOf(event) === undefined ? event : indexed[index++])
}

/** Later copies of a formal record carry its current parts and other metadata. */
export function mergeTranscriptEvents(earlier: TranscriptEvent[], later: TranscriptEvent[]): TranscriptEvent[] {
  const events: TranscriptEvent[] = []
  const ids = new Map<string, number>()
  const positions = new Map<number, number>()
  for (const page of [earlier, later]) {
    for (const event of page) {
      const id = event.message_id
      const position = positionOf(event)
      const byPosition = position === undefined ? undefined : positions.get(position)
      const byID = id ? ids.get(id) : undefined
      const sameSlot = byPosition !== undefined && (!id || !events[byPosition].message_id)
      const index = byID ?? (sameSlot ? byPosition : events.length)
      const oldPosition = byID === undefined ? undefined : positionOf(events[byID])
      if (oldPosition !== undefined && oldPosition !== position && positions.get(oldPosition) === index) {
        positions.delete(oldPosition)
      }
      if (id) ids.set(id, index)
      if (position !== undefined) positions.set(position, index)
      events[index] = event
    }
  }
  return orderEvents(events.filter((event, index) => {
    const position = positionOf(event)
    return position === undefined || positions.get(position) === index
  }))
}

/** An explicit reset replaces the latest server window. Ordinary frames can update or add records. */
export function applyTranscript(current: StreamWindow | null, message: StreamMessage): StreamWindow | null {
  const incoming = message.events ?? []
  const updates = message.updates ?? []
  if (!message.reset && message.next_cursor === undefined && message.status === undefined &&
      !incoming.length && !updates.length) return current
  if (message.resumed_from !== undefined && message.resumed_from !== current?.next_cursor) {
    if (current && message.next_cursor !== undefined && message.next_cursor <= current.next_cursor) return current
    throw new Error('Missing session window')
  }
  if (message.reset || !current) {
    return {
      session: message.session ?? current?.session ?? '',
      status: message.status ?? current?.status ?? '',
      events: mergeTranscriptEvents([], incoming),
      next_cursor: message.next_cursor ?? 0,
      checkpoint: message.checkpoint,
      previous_cursor: message.previous_cursor ?? (message.has_earlier === false ? 0 : undefined),
    }
  }
  if (message.next_cursor !== undefined && message.next_cursor < current.next_cursor) return current
  const status = message.status ?? current.status
  const cursor = message.next_cursor ?? current.next_cursor
  // The cursor, never the event time, distinguishes a replay from a new append.
  const append = message.next_cursor === current.next_cursor ? [] : incoming
  if (!updates.length && !append.length && cursor === current.next_cursor && status === current.status) return current

  let events = current.events
  if (updates.length) {
    events = [...events]
    const unmatched: TranscriptEvent[] = []
    for (const { index, event } of updates) {
      const candidate = events[index]
      const id = event.message_id
      const position = positionOf(event)
      const match = id
        ? candidate?.message_id === id ? index : events.findIndex(value => value.message_id === id)
        : position === undefined ? index : events.findIndex(value => positionOf(value) === position)
      if (match >= 0 && match < events.length) events[match] = event
      else if (id || position !== undefined) unmatched.push(event)
    }
    events = mergeTranscriptEvents(events, unmatched)
  }
  if (append.length) events = mergeTranscriptEvents(events, append)
  return { ...current, status, events, next_cursor: cursor, checkpoint: message.checkpoint }
}

export type ConversationRead = 'initial' | 'silent' | 'action' | 'verify'

// A connected socket can miss an update without closing. Compare a tiny
// window with the formal transcript, never with the locally prepended pages.
export async function needsWindowReload(
  mode: ConversationRead,
  ready: boolean,
  current: Transcript | null,
  probe: () => Promise<Transcript>,
): Promise<boolean> {
  if (!ready || !current || mode === 'silent') return true
  if (mode === 'initial') return false
  const tip = await probe()
  return tip.next_cursor !== current.next_cursor || tip.status !== current.status
}

export interface OlderHistory {
  pages?: number
  events: TranscriptEvent[]
  before: number
}

/**
 * A normal tail refresh can slide forward while a reader is above it. Keep
 * already loaded pages and the old window's prefix when both windows still
 * contain the same indexed records. The raw cursor belongs to the page's
 * boundary, so retain it separately from the displayed message positions.
 */
export function reconcileHistoryWindow(
  previous: Transcript | null,
  next: Transcript,
  older: OlderHistory,
): OlderHistory {
  const fresh = { events: [], before: next.previous_cursor ?? 0 }
  // A complete replacement supersedes even a matching cached prefix.
  if (!fresh.before || !previous || next.next_cursor < previous.next_cursor ||
      (next.previous_cursor ?? 0) > previous.next_cursor) return fresh
  const byID = new Map(next.events.filter(event => event.message_id).map(event => [event.message_id, event]))
  let matched = false
  for (const event of previous.events) {
    const other = event.message_id ? byID.get(event.message_id) : undefined
    if (!other) continue
    const position = positionOf(event)
    if (position !== positionOf(other)) return fresh
    if (position !== undefined) matched = true
  }
  const sameBoundary = !!next.previous_cursor && next.previous_cursor === previous.previous_cursor
  const sameFirst = !!previous.events[0]?.message_id && previous.events[0].message_id === next.events[0]?.message_id
  if (!matched && !(sameBoundary && sameFirst)) return fresh

  const first = next.events.find(event => positionOf(event) !== undefined)?.position
  const prefix = first === undefined ? [] : previous.events.filter(event => {
    const position = positionOf(event)
    return position !== undefined && position < first
  })
  if (prefix.length) {
    return {
      ...older,
      events: mergeTranscriptEvents(older.events, prefix),
      // A trimmed cache could have lost its original pagination cursor.
      before: older.before || (previous.previous_cursor === undefined ? fresh.before : 0),
    }
  }
  return older.events.length || sameBoundary ? older : fresh
}
