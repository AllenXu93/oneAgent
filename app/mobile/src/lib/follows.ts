import { refOf, type Session, type SessionFlags } from './api'
import { deleteSecret, readSecret, writeSecret } from './storage'

// Only follows already attributed to a connection can be retried. The old
// device-wide list cannot identify the account that made a decision.
const key = 'oneagent.followed'

export async function readFollows(scope: string): Promise<Set<string>> {
  if (!scope) return new Set()
  const raw = await readSecret(`${key}.${scope}`)
  if (!raw) return new Set()
  try {
    const list = JSON.parse(raw)
    if (!Array.isArray(list)) return new Set()
    return new Set(list.filter((item): item is string => typeof item === 'string'))
  } catch {
    return new Set()
  }
}

export async function writeFollows(scope: string, followed: Set<string>): Promise<void> {
  if (!scope) return
  const localKey = `${key}.${scope}`
  if (followed.size === 0) {
    await deleteSecret(localKey)
    return
  }
  await writeSecret(localKey, JSON.stringify([...followed].sort()))
}

// Use the oldest possible version for legacy follows. A simultaneous explicit
// change from another device must win, including an unfollow.
export function legacyFollows(sessions: Session[], followed: ReadonlySet<string>) {
  const remaining = new Set(followed)
  const changes: Record<string, SessionFlags> = {}
  for (const row of sessions) {
    const key = refOf(row)
    if (!followed.has(key)) continue
    if (row.follow || row.pin) remaining.delete(key)
    else changes[key] = { pin: { value: true, at: 1 } }
  }
  return { remaining, changes }
}

// Merge live and search versions before folding old follow flags into pins.
export function withPins(rows: Session[], legacy: ReadonlySet<string>): Session[] {
  return rows.map(row => {
    if (row.pin?.value) return row
    const followed = row.follow?.value ?? (!row.pin && legacy.has(refOf(row)))
    if (!followed) return row
    return { ...row, pin: { value: true, at: Math.max(row.pin?.at ?? 0, row.follow?.at ?? 1) } }
  })
}

// Clear the legacy flag in the same request so a delayed follow update
// cannot bring back an unpinned session.
export function togglePinFlags(row: Session): SessionFlags {
  const at = Math.max(Date.now(), (row.pin?.at ?? 0) + 1, (row.follow?.at ?? 0) + 1)
  return { pin: { value: !(row.pin?.value || row.follow?.value), at }, follow: { value: false, at } }
}

/** Session activity and a flag edit advance independent server clocks. */
export function mergeSessionFlags(row: Session, other: Session): Session {
  const follow = (other.follow?.at ?? 0) > (row.follow?.at ?? 0) ? other.follow : row.follow
  const pin = (other.pin?.at ?? 0) > (row.pin?.at ?? 0) ? other.pin : row.pin
  return follow === row.follow && pin === row.pin ? row : { ...row, follow, pin }
}
