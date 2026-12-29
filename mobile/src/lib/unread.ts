import { api, refOf, type Ref, type Session } from './api'
import { isLive } from './format'
import { readJSON, writeJSON } from './storage'

// The phone keeps a separate baseline and read marks for each connection.
const key = 'oneagent.read'
// A mark written just before a file's modified time must not leave a dot
// behind; the desktop allows the same two seconds.
const slack = 2000

export interface ReadState {
  /** Sessions updated at or before this were read when the list first loaded. */
  since: string
  /** Sessions opened since then, with the update time that was on screen. */
  at: Record<string, string>
  /** Completion suppression tracks openings even before the first list. */
  completionAt?: Record<string, string>
}

type ScopedRead = {
  state: Promise<ReadState>
  writing: Promise<ReadState | null>
}

const scopes = new Map<string, ScopedRead>()

function parse(iso?: string): number {
  const at = iso ? Date.parse(iso) : NaN
  return Number.isFinite(at) ? at : 0
}

function validMarks(value: unknown): value is Record<string, string> {
  return !!value && typeof value === 'object' && !Array.isArray(value) &&
    Object.values(value).every(item => typeof item === 'string')
}

async function restoreRead(scope: string): Promise<ReadState> {
  const saved = await readJSON<ReadState>(`${key}.${scope}`)
  if (saved && typeof saved.since === 'string' && validMarks(saved.at)) {
    return { since: saved.since, at: saved.at, completionAt: validMarks(saved.completionAt) ? saved.completionAt : undefined }
  }
  // Older completion marks already recorded their connection. Only those
  // have an owner that can be verified in the old device-wide record.
  const legacy = await readJSON<{ completionAt?: Record<string, unknown> }>(key)
  const completionAt = legacy?.completionAt?.[scope]
  return { since: '', at: {}, completionAt: validMarks(completionAt) ? completionAt : undefined }
}

function scopedRead(scope: string): ScopedRead {
  let entry = scopes.get(scope)
  if (!entry) {
    entry = { state: restoreRead(scope), writing: Promise.resolve(null) }
    scopes.set(scope, entry)
  }
  return entry
}

export function loadRead(scope: string): Promise<ReadState> {
  return scope ? scopedRead(scope).state : Promise.resolve({ since: '', at: {} })
}

function updateRead(scope: string, update: (state: ReadState) => ReadState | null): Promise<ReadState | null> {
  if (!scope) return Promise.resolve(null)
  const entry = scopedRead(scope)
  entry.writing = entry.writing.then(async () => {
    const next = update(await entry.state)
    if (next) {
      entry.state = Promise.resolve(next)
      await writeJSON(`${key}.${scope}`, next).catch(() => {})
    }
    return next
  }).catch(() => null)
  return entry.writing
}

/**
 * initializeRead starts everything on the first list as read: a fresh connection
 * must not open with every session the machine ever ran marked unread.
 */
export function initializeRead(scope: string, sessions: Session[], now: number): Promise<ReadState | null> {
  return updateRead(scope, state => {
    if (state.since) return null
    let since = 0
    for (const session of sessions) since = Math.max(since, parse(session.updated_at))
    return { ...state, since: new Date(since || now).toISOString() }
  })
}

/** ReadShare is the gateway that should learn a read mark too. */
export interface ReadShare {
  gateway: string
  token: string
  ref: Ref
}

/**
 * markRead records that a session was on screen up to at. With share, the mark
 * also goes to the gateway, so the desktop and other phones drop the dot.
 */
export async function markRead(sessionKey: string, at: string | undefined, scope: string, share?: ReadShare): Promise<void> {
  const when = parse(at)
  if (!sessionKey || !when || !scope) return
  const stamp = new Date(when).toISOString()
  const next = await updateRead(scope, state => {
    const readAt = Math.max(parse(state.at[sessionKey]), parse(state.since))
    const updateOrdinary = when > readAt
    const updateCompletion = when > parse(state.completionAt?.[sessionKey])
    if (!updateOrdinary && !updateCompletion) return null
    return {
      ...state,
      at: updateOrdinary ? { ...state.at, [sessionKey]: stamp } : state.at,
      completionAt: updateCompletion ? { ...state.completionAt, [sessionKey]: stamp } : state.completionAt,
    }
  })
  // Sharing is best effort. The local mark still applies if the gateway is unreachable.
  if (next && share) void api.markRead(share.gateway, share.token, share.ref, stamp).catch(() => {})
}

/** unreadSessions names the rows that changed since they were last read. */
export function unreadSessions(sessions: Session[], state: ReadState | null): Set<string> {
  const out = new Set<string>()
  if (!state?.since) return out
  const since = parse(state.since)
  if (!since) return out
  for (const session of sessions) {
    // Subagents still surface questions but don't add ordinary unread dots.
    if (session.parent_thread_id && session.parent_thread_id !== session.native_id) continue
    if (session.archived || isLive(session)) continue
    const updated = parse(session.updated_at)
    if (!updated) continue
    // The gateway's mark covers every device signed in to it; the phone's own
    // mark covers what it read before the gateway kept marks.
    const readAt = Math.max(
      since,
      parse(state.at[refOf(session)]),
      parse(session.read_at),
    )
    if (updated > readAt + slack) out.add(refOf(session))
  }
  return out
}

/**
 * unreadConversations counts conversations rather than rows. A forked session
 * repeats its history under a new file with the same title, so the badge must
 * not count the same conversation twice; the desktop groups them the same way.
 */
export function unreadConversations(sessions: Session[], unread: Set<string>): number {
  const groups = new Set<string>()
  for (const session of sessions) {
    if (!unread.has(refOf(session))) continue
    const name = session.title?.trim()
    groups.add(name ? JSON.stringify([session.machine, session.engine, session.cwd, name]) : refOf(session))
  }
  return groups.size
}
