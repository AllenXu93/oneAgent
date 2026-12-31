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
    if (row.follow) remaining.delete(key)
    else changes[key] = { follow: { value: true, at: 1 } }
  }
  return { remaining, changes }
}

/** Session activity and a flag edit advance independent server clocks. */
export function mergeSessionFlags(row: Session, other: Session): Session {
  const follow = (other.follow?.at ?? 0) > (row.follow?.at ?? 0) ? other.follow : row.follow
  const pin = (other.pin?.at ?? 0) > (row.pin?.at ?? 0) ? other.pin : row.pin
  return follow === row.follow && pin === row.pin ? row : { ...row, follow, pin }
}
