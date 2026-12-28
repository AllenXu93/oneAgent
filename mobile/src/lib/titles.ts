import { refOf, type Session } from './api'
import { readJSON, writeJSON } from './storage'

// A local title can override the native title only for its recorded
// connection. The old device-wide title list lacks that ownership.
const key = 'oneagent.titles'

const titlesByScope = new Map<string, Promise<Record<string, string>>>()
let writing: Promise<void> = Promise.resolve()

function valid(value: unknown): value is Record<string, string> {
  return !!value && typeof value === 'object' && !Array.isArray(value) &&
    Object.values(value as Record<string, unknown>).every((item) => typeof item === 'string')
}

export function loadTitles(scope: string): Promise<Record<string, string>> {
  if (!scope) return Promise.resolve({})
  let titles = titlesByScope.get(scope)
  if (!titles) {
    titles = readJSON<Record<string, string>>(`${key}.${scope}`).then(saved => valid(saved) ? saved : {})
    titlesByScope.set(scope, titles)
  }
  return titles
}

/** forgetLocalTitle removes the local override once a shared title was saved. */
export function forgetLocalTitle(scope: string, session: Session): Promise<void> {
  if (!scope) return Promise.resolve()
  const id = refOf(session)
  writing = writing
    .then(async () => {
      const current = await loadTitles(scope)
      if (!(id in current)) return
      const next = { ...current }
      delete next[id]
      titlesByScope.set(scope, Promise.resolve(next))
      await writeJSON(`${key}.${scope}`, next)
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
