import { api, refOf, type Ref, type Session } from './api'
import { isLive } from './format'
import { readJSON, writeJSON } from './storage'

// The phone keeps its own read state, as the desktop window does: the agent
// CLIs store no notion of having been read. A session is unread when it has
// changed since the user last opened it, and a running turn is not unread
// until it finishes.
const key = 'oneagent.read'
// A mark written just before a file's modified time must not leave a dot
// behind; the desktop allows the same two seconds.
const slack = 2000

export interface ReadState {
  /** Sessions updated at or before this were read when the list first loaded. */
  since: string
  /** Sessions opened since then, with the update time that was on screen. */
  at: Record<string, string>
  /** Completion suppression is local to the gateway and its bearer. */
  completionAt?: Record<string, Record<string, string>>
}

let cache: ReadState | null = null
let loading: Promise<ReadState> | null = null
let writing: Promise<void> = Promise.resolve()

function parse(iso?: string): number {
  const at = iso ? Date.parse(iso) : NaN
  return Number.isFinite(at) ? at : 0
}

export function loadRead(): Promise<ReadState> {
  if (cache) return Promise.resolve(cache)
  if (!loading) {
    loading = readJSON<ReadState>(key).then((saved) => {
      if (
        saved &&
        typeof saved.since === 'string' &&
        saved.at &&
        typeof saved.at === 'object' &&
        !Array.isArray(saved.at)
      ) {
        cache = saved
      } else {
        cache = { since: '', at: {} }
      }
      return cache
    })
  }
  return loading
}

/**
 * initializeRead starts everything on the first list as read: a fresh install
 * must not open with every session the machine ever ran marked unread. It
 * returns the state it stored, or null when the list was initialized already.
 */
export function initializeRead(sessions: Session[], now: number): Promise<ReadState | null> {
  let initialized: ReadState | null = null
  writing = writing
    .then(async () => {
      const state = await loadRead()
      if (state.since) return
      // The newest row seen is the mark: every row listed now is read, and
      // anything that changes afterwards is newer than it.
      let since = 0
      for (const session of sessions) since = Math.max(since, parse(session.updated_at))
      if (!since) since = now
      initialized = { ...state, since: new Date(since).toISOString(), at: {} }
      cache = initialized
      await writeJSON(key, initialized)
    })
    .catch(() => {})
  return writing.then(() => initialized)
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
export function markRead(sessionKey: string, at?: string, scope?: string, share?: ReadShare): Promise<void> {
  const when = parse(at)
  if (!sessionKey || !when) return writing
  writing = writing
    .then(async () => {
      const state = await loadRead()
      // Anything not newer than the first-list mark is read already.
      const readAt = parse(state.at[sessionKey] ?? state.since)
      const scopeAt = scope ? state.completionAt?.[scope] : undefined
      const scoped = scope && when > parse(scopeAt?.[sessionKey])
      const updateRead = state.since && when > readAt
      if (!scoped && !updateRead) return
      const stamp = new Date(when).toISOString()
      const next: ReadState = {
        ...state,
        at: updateRead ? { ...state.at, [sessionKey]: stamp } : state.at,
        completionAt: scoped
          ? { ...state.completionAt, [scope]: { ...scopeAt, [sessionKey]: stamp } }
          : state.completionAt,
      }
      cache = next
      await writeJSON(key, next)
      // Sharing is best effort: an old gateway or a dead link leaves the
      // phone's own mark in charge.
      if (share) void api.markRead(share.gateway, share.token, share.ref, stamp).catch(() => {})
    })
    .catch(() => {})
  return writing
}

/** unreadSessions names the rows that changed since they were last read. */
export function unreadSessions(sessions: Session[], state: ReadState | null): Set<string> {
  const out = new Set<string>()
  if (!state?.since) return out
  const since = parse(state.since)
  if (!since) return out
  for (const session of sessions) {
    if (session.archived || isLive(session)) continue
    const updated = parse(session.updated_at)
    if (!updated) continue
    // The gateway's mark covers every device signed in to it; the phone's own
    // mark covers what it read before the gateway kept marks.
    const readAt = Math.max(
      parse(state.at[refOf(session)] ?? state.since),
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
    groups.add(name ? `${session.engine}\u0000${session.cwd}\u0000${name}` : refOf(session))
  }
  return groups.size
}
