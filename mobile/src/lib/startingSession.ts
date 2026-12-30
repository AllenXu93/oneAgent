import type { Ref, RunResult, Session, Transcript } from './api'
import type { PendingSend } from './pendingSend'

export type NewDraft = Extract<PendingSend, { kind: 'create' }>
export type StartingSession = { draft: NewDraft; result?: RunResult }

// A run receipt can precede both the CLI's native ID and its first upload.
// Never guess from the latest row, directory or prompt.
export function startedRow(start: StartingSession, rows: Session[]) {
  const { draft: { input }, result } = start
  if (!result) return
  const engine = result.engine || input.engine
  return rows.find(row => row.machine === input.machine && row.engine === engine && row.native_id &&
    (result.native_id ? row.native_id === result.native_id : !!result.id && row.managed_id === result.id))
}

export function firstMessage(draft: NewDraft) {
  return { text: draft.input.prompt, images: draft.images, at: new Date(draft.created).toISOString() }
}

// Attachment paths and text may change on the worker. The new conversation
// owns exactly one initial prompt, which may also have aged out of the tail.
export function hasOpeningPrompt(page: Transcript | null) {
  return !!page?.previous_cursor || !!page?.events.some(event =>
    event.type === 'user' && (event.text?.trim() || event.parts?.length))
}

// Bridge the route replacement without putting the prompt or images in the URL.
// The connection identity changes even when logging back into the same gateway.
type Connection = () => boolean
const openings = new WeakMap<Connection, { ref: Ref; message: ReturnType<typeof firstMessage> }>()

export function rememberOpening(connection: Connection, ref: Ref, draft: NewDraft) {
  if (connection()) openings.set(connection, { ref, message: firstMessage(draft) })
}

export function openingMessage(connection: Connection, ref: Ref) {
  const entry = openings.get(connection)
  if (entry && connection() && entry.ref.machine === ref.machine && entry.ref.engine === ref.engine &&
      entry.ref.native_id === ref.native_id) return entry.message
}

export function clearOpening(connection: Connection, message: ReturnType<typeof firstMessage>) {
  if (openings.get(connection)?.message === message) openings.delete(connection)
}
