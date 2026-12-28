import type { Ref, Transcript } from './api'
import type { Turn } from './turns'

export interface CompletionTarget {
  session: string
  turn_id: string
  status: 'completed' | 'failed'
}

export interface Completion extends CompletionTarget {
  id: number
  machine: string
  title?: string
  finished_at: string
}

export interface CompletionPage {
  items: Completion[]
  next: number
}

export interface DeviceRegistration {
  device_id: string
  push_token: string
  preview_titles: boolean
}

// Match store.ParseRef: a machine name can itself contain a colon.
export function completionRef(session: string): Ref | null {
  const last = session.lastIndexOf(':')
  const middle = session.lastIndexOf(':', last - 1)
  if (middle < 1 || last <= middle + 1 || last === session.length - 1) return null
  return { machine: session.slice(0, middle), engine: session.slice(middle + 1, last), native_id: session.slice(last + 1) }
}

// Match store.Ref.ManagedCompletionID for the read-only early-failure entry.
export function completionOnly(ref: Ref): boolean {
  return /^~oneagent-[0-9a-fA-F]{24}$/.test(ref.native_id)
}

function identifier(value: unknown): value is string {
  return typeof value === 'string' && value.trim() !== '' && value.length <= 1024 &&
    !/[\p{Cc}\p{Cs}/?#\\]/u.test(value)
}

// Only our fixed route and these three fields can cross the push boundary.
export function completionTarget(data: unknown): CompletionTarget | null {
  if (!data || typeof data !== 'object') return null
  const { session, turn_id, status } = data as Partial<CompletionTarget>
  if (!identifier(session) || !completionRef(session) || !identifier(turn_id)) return null
  if (status !== 'completed' && status !== 'failed') return null
  return { session, turn_id, status }
}

export function boundCompletionTarget(data: unknown, deviceId: string | undefined) {
  if (!deviceId) return null
  const target = completionTarget(data)
  if (!target) return null
  const { device_id } = data as { device_id?: unknown }
  return device_id === deviceId ? target : null
}

// Local notifications are scheduled by this app, so the current connection's
// scope stands in for the push registration binding.
export function localCompletionTarget(data: unknown, scope: string) {
  if (!scope) return null
  const target = completionTarget(data)
  if (!target) return null
  return (data as { local_scope?: unknown }).local_scope === scope ? target : null
}

export function completionKey(target: CompletionTarget) {
  return JSON.stringify([target.session, target.turn_id])
}

export function completionText(target: CompletionTarget, previewTitle?: string) {
  const label = target.status === 'failed' ? 'oneAgent · 任务失败' : 'oneAgent · 任务完成'
  return previewTitle ? label + ' · ' + previewTitle : label
}

interface Viewport {
  scope: string
  session: string
  turns: Set<string>
}

// Covered stack screens keep their lists mounted. Only the focused list owns
// this viewport until blur.
export const visibleTurns = { current: null as Viewport | null }

export function shouldShowCompletion(item: Completion, visible: Viewport | null, readAt?: string) {
  if (visible?.session === item.session) return !visible.turns.has(item.turn_id)
  return !(Date.parse(readAt ?? '') >= Date.parse(item.finished_at))
}

export function completionReady(turn?: Pick<Turn, 'blocks'> | null) {
  return turn?.blocks.some(block => block.kind === 'assistant' || block.kind === 'error') ?? false
}

// Zero establishes a silent baseline. A stored cursor resumes a device that
// reconnects or restarts.
export function completionFeed(cursor = 0) {
  let after = Number.isSafeInteger(cursor) && cursor > 0 ? cursor : 0
  let baseline = after === 0
  const seen = new Set<string>()
  const presented = new Set<string>()
  function remember(keys: Set<string>, key: string) {
    keys.add(key)
    if (keys.size > 1024) keys.delete(keys.values().next().value!)
  }
  return {
    get after() { return after },
    claimPresentation(target: CompletionTarget) {
      const key = completionKey(target)
      if (presented.has(key)) return false
      remember(presented, key)
      return true
    },
    consume(page: CompletionPage, limit: number) {
      if (!Number.isSafeInteger(page.next) || page.next < after || !Array.isArray(page.items)) {
        throw new Error('无效的完成提醒游标')
      }
      const events: Completion[] = []
      for (const item of page.items) {
        if (!completionTarget(item) || !Number.isSafeInteger(item.id) || item.id <= after || item.id > page.next) continue
        const key = completionKey(item)
        if (!seen.has(key) && !presented.has(key) && !baseline) events.push(item)
        remember(seen, key)
      }
      const more = page.items.length >= limit && page.next > after
      after = page.next
      if (!more) baseline = false
      return { events, more }
    },
  }
}

const firstWindow = 200
const largestWindow = 1600
export interface TurnCheckpoint { tail: number; cursor: number; limited: boolean; before?: number }

// The gateway exposes bounded tail windows. Expand geometrically, discard
// unrelated records on each step, and stop at a fixed ceiling.
export async function readCompletionTurn(
  turnId: string,
  read: (tail: number) => Promise<Transcript>,
  previous?: TurnCheckpoint,
  live = () => true,
) {
  let tail = firstWindow
  while (live()) {
    const transcript = await read(tail)
    if (!live()) return null
    const records = transcript.events ?? []
    const cursor = transcript.next_cursor
    const first = records.findIndex(event => event.turn_id === turnId)
    const before = transcript.previous_cursor
    const needsOlder = (!!before || (records.length === tail && !records[0]?.position)) && first <= 0
    if (needsOlder && tail < largestWindow) {
      // A fresh recent window is enough to detect appended events. A known
      // older window only needs revisiting when the transcript changes.
      if (previous?.cursor === cursor && previous.tail > tail) return null
      tail = Math.min(largestWindow, tail * 2)
      continue
    }
    return {
      events: records.filter(event => event.turn_id === turnId),
      checkpoint: { tail, cursor, limited: needsOlder, before: needsOlder ? before : undefined },
    }
  }
  return null
}

// One explicit tap reads one preceding raw window. Cursors are opaque, so
// late imports can legally make a preceding page's cursor numerically larger.
export async function earlierCompletionTurn(
  turnId: string,
  current: NonNullable<Awaited<ReturnType<typeof readCompletionTurn>>>,
  read: (tail: number, before: number) => Promise<Transcript>,
  live: () => boolean,
) {
  const before = current.checkpoint.before
  if (!before || !live()) return null
  const page = await read(largestWindow, before)
  if (!live()) return null
  if (page.previous_cursor === before || page.next_cursor === before) throw new Error('历史分页位置无效，请重试本轮')
  const records = page.events ?? []
  const first = records.findIndex(event => event.turn_id === turnId)
  const more = first <= 0 && (first === 0 || !records.length || !current.events.length)
    ? page.previous_cursor : undefined
  return {
    events: [...records.filter(event => event.turn_id === turnId), ...current.events],
    checkpoint: { ...current.checkpoint, limited: !!more, before: more },
  }
}
