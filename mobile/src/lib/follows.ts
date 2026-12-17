import { refOf, type Session, type SessionFlags } from './api'
import { deleteSecret, readSecret, writeSecret } from './storage'

// Legacy device-only follows are retained until the gateway confirms each
// decision. Never upload refs outside the signed-in gateway's visible list.
const key = 'oneagent.followed'

export async function readFollows(): Promise<Set<string>> {
  const raw = await readSecret(key)
  if (!raw) return new Set()
  try {
    const list = JSON.parse(raw)
    if (!Array.isArray(list)) return new Set()
    return new Set(list.filter((item): item is string => typeof item === 'string'))
  } catch {
    return new Set()
  }
}

export async function writeFollows(followed: Set<string>): Promise<void> {
  if (followed.size === 0) {
    await deleteSecret(key)
    return
  }
  await writeSecret(key, JSON.stringify([...followed].sort()))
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
