import { refOf, type Session } from './api'
import { readJSON, writeJSON } from './storage'

// The phone keeps its own title for a session, as the desktop keeps titles for
// collected sessions in its preferences. The CLIs own the transcript title, so
// an override is a view, never a rewrite of the agent's record.
const key = 'oneagent.titles'

let cache: Record<string, string> | null = null
let loading: Promise<Record<string, string>> | null = null
let writing: Promise<void> = Promise.resolve()

function valid(value: unknown): value is Record<string, string> {
  return !!value && typeof value === 'object' && !Array.isArray(value) &&
    Object.values(value as Record<string, unknown>).every((item) => typeof item === 'string')
}

export function loadTitles(): Promise<Record<string, string>> {
  if (cache) return Promise.resolve(cache)
  if (!loading) {
    loading = readJSON<Record<string, string>>(key).then((saved) => {
      cache = valid(saved) ? saved : {}
      return cache
    })
  }
  return loading
}

/** renameSession stores name for one session; an empty name clears it. */
export function renameSession(session: Session, name: string): Promise<void> {
  const id = refOf(session)
  const value = name.trim()
  writing = writing
    .then(async () => {
      const current = await loadTitles()
      const next = { ...current }
      if (value) next[id] = value
      else delete next[id]
      cache = next
      await writeJSON(key, next)
    })
    .catch(() => {})
  return writing
}

/** applyTitles returns sessions carrying the phone's chosen titles. */
export function applyTitles(sessions: Session[], titles: Record<string, string>): Session[] {
  if (!Object.keys(titles).length) return sessions
  let changed = false
  const named = sessions.map((session) => {
    const name = titles[refOf(session)]
    if (!name || name === session.title) return session
    changed = true
    return { ...session, title: name }
  })
  return changed ? named : sessions
}
