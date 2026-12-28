import type { DraftImage } from './imageDrafts'

type Draft = { text: string; images: DraftImage[] }
// Auth gives each login (even A → B → A) its own stable identity. No token,
// file bytes or draft contents are copied into persistent preference storage.
type Connection = () => boolean
const drafts = new WeakMap<Connection, Map<string, { value: Draft; until: number }>>()
const lifetime = 20 * 60_000

export function composerDraft(connection: Connection, session: string, now = Date.now()): Draft {
  const entries = drafts.get(connection)
  const saved = entries?.get(session)
  if (saved && saved.until > now && connection()) return saved.value
  entries?.delete(session)
  return { text: '', images: [] }
}

export function saveComposerDraft(connection: Connection, session: string, value?: Draft, now = Date.now()) {
  if (!connection()) return
  const entries = drafts.get(connection) ?? new Map<string, { value: Draft; until: number }>()
  entries.delete(session)
  if (!value || (!value.text && !value.images.length)) return
  if (entries.size >= 12) entries.delete(entries.keys().next().value!)
  entries.set(session, { value, until: now + lifetime })
  drafts.set(connection, entries)
}
