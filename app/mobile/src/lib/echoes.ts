import type { QueueEntry, TranscriptEvent } from './api'
import type { Turn } from './turns'
import type { SummaryRow } from './summary'
import type { DraftImage } from './imageDrafts'
import { matchesImagePrompt } from './results.ts'

// Echo is a message typed here that the transcript has not caught up with. It
// is drawn as the user's own bubble with a sending mark until the real event
// arrives, so a send never looks lost while a machine resumes or uploads.
export interface Echo {
  id: string
  text: string
  at: string
  images: DraftImage[]
  /** The send receipt binds a draft to the CLI's formal user event. */
  accepted?: boolean
  turnID?: string
  // The newest event the transcript had when this message was sent. A real
  // event at or after it is the one this echo was waiting for, so matching
  // stays off the phone's clock, which may differ from the machine's.
  afterPosition?: number
  afterTurnID?: string
  /** Last completed transcript turn when sending from an idle session. */
  completedKey?: string
  after: string
}

// The watch can announce "running" before delivering the new prompt. That
// status does not restart the previous turn or make it a valid cancel target.
export function awaitingNextTurn(echoes: Echo[], latest?: Turn): boolean {
  return !!latest && echoes.some(echo => echo.completedKey === latest.key &&
    !(echo.turnID && echo.turnID === latest.id))
}

// Queued is a message waiting behind the running turn. The turn ID is what
// steer and remove act on.
export interface Queued {
  missingImages?: boolean
  turnID: string
  text: string
  steerable: boolean
  images: DraftImage[]
}

// belongsToEcho reports whether a transcript entry is the message the echo is
// waiting for. The receipt names a oneAgent turn (`turn_…`). A line read from
// a native CLI file reaches the transcript before the daemon links it to that
// managed turn, under a canonical placeholder (`c<ordinal>`) or no turn id, so
// only a different oneAgent turn proves the event is someone else's message.
function belongsToEcho(event: TranscriptEvent, echo: Echo): boolean {
  if (event.type !== 'user') return false
  if (event.turn_id && event.turn_id !== echo.turnID && event.turn_id.startsWith('turn_')) return false
  if (echo.afterPosition && event.position) {
    if (event.position <= echo.afterPosition) return false
  } else {
    const from = Date.parse(echo.after)
    if (Number.isFinite(from) && Date.parse(event.ts) < from) return false
  }
  return echo.images.length
    ? matchesImagePrompt(event.parts, echo.text, echo.images.length)
    : event.text === echo.text
}

// settleEchoes matches formal events at or after the previous transcript tip.
// The receipt narrows matching to the accepted turn and exactly one user message.
export function settleEchoes(
  state: { session: string; items: Echo[] },
  session: string,
  events: TranscriptEvent[],
): { session: string; items: Echo[] } {
  if (state.session !== session) return { session, items: [] }
  if (!state.items.length || !events.length) return state
  const used = new Set<number>()
  const kept = state.items.filter((echo) => {
    if (!echo.accepted || !echo.turnID) return true
    const matches: number[] = []
    events.forEach((event, i) => {
      if (used.has(i) || !belongsToEcho(event, echo)) return
      matches.push(i)
    })
    if (matches.length !== 1) return true
    used.add(matches[0])
    return false
  })
  return kept.length === state.items.length ? state : { session, items: kept }
}

// A summary only includes the first prompt. For input steered into the
// same turn, wait for its own event instead of matching the original prompt.
export function settleSummaryEchoes(state: { session: string; items: Echo[] }, rows: SummaryRow[]) {
  const kept = state.items.filter(echo => {
    if (!echo.accepted || !echo.turnID || echo.turnID === echo.afterTurnID) return true
    const row = rows.find(row => row.id === echo.turnID)
    if (!row) return true
    return echo.images.length
      ? !matchesImagePrompt(row.user_parts, echo.text, echo.images.length)
      : row.user !== echo.text
  })
  return kept.length === state.items.length ? state : { ...state, items: kept }
}

// dropStarted removes queued rows whose turn is already in the transcript.
export function dropStarted(
  state: { session: string; items: Queued[] },
  session: string,
  events: TranscriptEvent[],
): { session: string; items: Queued[] } {
  if (state.session !== session || !state.items.length) return state
  const started = new Set(events.map((event) => event.turn_id).filter(Boolean))
  const kept = state.items.filter((item) => !started.has(item.turnID))
  return kept.length === state.items.length ? state : { session, items: kept }
}

// Only a full successful snapshot can remove tasks withdrawn on another device.
// Local image previews are useful while mounted but never supply the queue order.
export function reconcileQueue(
  current: { session: string; items: Queued[] },
  session: string,
  rows: QueueEntry[],
  events: TranscriptEvent[],
  saved?: (turn: string) => Pick<Queued, 'images' | 'text'> | undefined,
) {
  const local = new Map(current.session === session ? current.items.map(item => [item.turnID, item]) : [])
  const seen = new Set<string>()
  const items: Queued[] = []
  for (const row of rows) {
    if (!row.turn_id || seen.has(row.turn_id)) continue
    seen.add(row.turn_id)
    const draft = local.get(row.turn_id) ?? saved?.(row.turn_id)
    const images = draft?.images ?? []
    items.push({
      turnID: row.turn_id,
      text: draft?.text ?? row.text ?? '',
      images,
      ...(row.has_images && !images.length && { missingImages: true }),
      steerable: !!row.steerable && !row.separate_turn,
    })
  }
  return dropStarted({ session, items }, session, events)
}
