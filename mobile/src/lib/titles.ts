import { refOf, type Session } from './api'
import { readJSON, writeJSON } from './storage'

// Preserve old device-specific titles until the owner supplies a shared name
// or the reader saves or clears the title through the shared rename endpoint.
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

/** forgetLocalTitle removes the legacy override once a shared title was saved. */
export function forgetLocalTitle(session: Session): Promise<void> {
  const id = refOf(session)
  writing = writing
    .then(async () => {
      const current = await loadTitles()
      if (!(id in current)) return
      const next = { ...current }
      delete next[id]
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
    if (session.custom_title || !name || name === session.title) return session
    changed = true
    return { ...session, title: name }
  })
  return changed ? named : sessions
}
