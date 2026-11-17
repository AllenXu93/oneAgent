import { deleteSecret, readSecret, writeSecret } from './storage'

// Follows are the phone's own list: a session kept in the 关注 tab after it
// stops being recent. The list is small and not secret, but SecureStore is the
// only durable store this app already has; a few dozen refs fit comfortably.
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
