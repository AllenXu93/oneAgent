import { Platform } from 'react-native'
import * as SecureStore from 'expo-secure-store'

// The token is a credential, so it belongs in the Keychain, not in plain
// AsyncStorage. The web fallback only exists so the router stays runnable in a
// browser during development; the phone build never takes that branch.
const webSecrets = new Map<string, string>()

export async function readSecret(key: string, required = false): Promise<string | null> {
  try {
    if (Platform.OS === 'web') {
      // Never restore credentials persisted by earlier development previews.
      try { localStorage.removeItem(key) } catch { /* storage unavailable */ }
      return webSecrets.get(key) ?? null
    }
    return await SecureStore.getItemAsync(key)
  } catch (error) {
    if (required) throw error
    return null
  }
}

export async function writeSecret(key: string, value: string): Promise<void> {
  if (Platform.OS === 'web') {
    webSecrets.set(key, value)
    return
  }
  await SecureStore.setItemAsync(key, value)
}

export async function deleteSecret(key: string, required = false): Promise<void> {
  try {
    if (Platform.OS === 'web') {
      webSecrets.delete(key)
      try { localStorage.removeItem(key) } catch { /* storage unavailable */ }
    } else await SecureStore.deleteItemAsync(key)
  } catch (error) {
    if (required) throw error
  }
}

// SecureStore warns above 2 KB per value on iOS, and a preference that grows
// with use (one read mark per session opened) will pass that. The value is
// split into chunks; the key itself holds how many there are.
const chunkSize = 1500

export async function readJSON<T>(key: string): Promise<T | null> {
  const count = Number(await readSecret(key))
  if (!Number.isInteger(count) || count <= 0) return null
  const parts: string[] = []
  for (let i = 0; i < count; i++) {
    const part = await readSecret(`${key}.${i}`)
    if (part == null) return null
    parts.push(part)
  }
  try {
    return JSON.parse(parts.join('')) as T
  } catch {
    return null
  }
}

export async function writeJSON(key: string, value: unknown): Promise<void> {
  const text = JSON.stringify(value)
  const parts: string[] = []
  let start = 0
  let offset = 0
  let size = 0
  for (const char of text) {
    const codePoint = char.codePointAt(0)!
    const bytes = codePoint <= 0x7f ? 1 : codePoint <= 0x7ff ? 2 : codePoint <= 0xffff ? 3 : 4
    if (size + bytes > chunkSize) {
      parts.push(text.slice(start, offset))
      start = offset
      size = 0
    }
    offset += char.length
    size += bytes
  }
  parts.push(text.slice(start))
  for (const [index, part] of parts.entries()) await writeSecret(`${key}.${index}`, part)
  // A shorter value leaves older chunks behind; drop them before the manifest,
  // so a reader never sees a count that points at stale text.
  for (let i = parts.length; ; i++) {
    if ((await readSecret(`${key}.${i}`)) == null) break
    await deleteSecret(`${key}.${i}`)
  }
  await writeSecret(key, String(parts.length))
}

export async function deleteJSON(key: string): Promise<void> {
  // An interrupted first write has consecutive chunks but no manifest.
  // Work backwards so a second interruption leaves a discoverable prefix.
  const manifest = await readSecret(key, true)
  let count = Number(manifest)
  if (!Number.isSafeInteger(count) || count < 0) throw new Error('无效的分段记录')
  if (!manifest) {
    while (await readSecret(`${key}.${count}`, true) != null) count++
  }
  for (let i = count - 1; i >= 0; i--) await deleteSecret(`${key}.${i}`, true)
  if (manifest) await deleteSecret(key, true)
}
