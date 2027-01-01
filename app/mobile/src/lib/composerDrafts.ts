import type { DraftImage } from './imageDrafts'

type Draft = { text: string; images: DraftImage[] }
// Auth gives each login (even A → B → A) its own stable identity. No token,
// file bytes or draft contents are copied into persistent preference storage.
type Connection = () => boolean
const lifetime = 20 * 60_000

// Keep separate limits so a long queue never evicts a conversation draft.
function draftCache<T>() {
  type Entry = { value: T; until: number }
  const cache = new WeakMap<Connection, Map<string, Entry>>()
  function read(connection: Connection, key: string, now = Date.now()) {
    const entries = cache.get(connection)
    const saved = entries?.get(key)
    if (saved && saved.until > now && connection()) return saved.value
    entries?.delete(key)
  }
  function write(connection: Connection, key: string, value?: T, now = Date.now()) {
    if (!connection()) return
    const entries = cache.get(connection) ?? new Map<string, Entry>()
    entries.delete(key)
    if (value === undefined) return
    if (entries.size >= 12) entries.delete(entries.keys().next().value!)
    entries.set(key, { value, until: now + lifetime })
    cache.set(connection, entries)
  }
  return { read, write }
}

const drafts = draftCache<Draft>()
export const queuedDrafts = draftCache<Draft>()
export const alternateDrafts = draftCache<Draft[]>()

export function composerDraft(connection: Connection, session: string, now = Date.now()): Draft {
  return drafts.read(connection, session, now) ?? { text: '', images: [] }
}

export function saveComposerDraft(connection: Connection, session: string, value?: Draft, now = Date.now()) {
  drafts.write(connection, session, value && (value.text || value.images.length) ? value : undefined, now)
}

export function queuedKey(session: string, turn: string) {
  return JSON.stringify([session, turn])
}

export function restoreComposer(connection: Connection, session: string, draft: Draft, others: Draft[], rotate = false) {
  const current = composerDraft(connection, session)
  const next = rotate ? others.slice(1) : [...others]
  if (current.text || current.images.length) next.push(current)
  saveComposerDraft(connection, session, draft)
  alternateDrafts.write(connection, session, next.length ? next : undefined)
  return next
}
