import { Platform } from 'react-native'
import * as SecureStore from 'expo-secure-store'

// The token is a credential, so it belongs in the Keychain, not in plain
// AsyncStorage. The web fallback only exists so the router stays runnable in a
// browser during development; the phone build never takes that branch.
export async function readSecret(key: string): Promise<string | null> {
  if (Platform.OS === 'web') {
    try {
      return localStorage.getItem(key)
    } catch {
      return null
    }
  }
  try {
    return await SecureStore.getItemAsync(key)
  } catch {
    return null
  }
}

export async function writeSecret(key: string, value: string): Promise<void> {
  if (Platform.OS === 'web') {
    try {
      localStorage.setItem(key, value)
    } catch {
      // A private window can refuse storage; the in-memory session still works.
    }
    return
  }
  await SecureStore.setItemAsync(key, value)
}

export async function deleteSecret(key: string): Promise<void> {
  if (Platform.OS === 'web') {
    try {
      localStorage.removeItem(key)
    } catch {
      // Nothing to clean up.
    }
    return
  }
  try {
    await SecureStore.deleteItemAsync(key)
  } catch {
    // Deleting a missing key is not a failure worth showing.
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
  const count = Math.max(1, Math.ceil(text.length / chunkSize))
  for (let i = 0; i < count; i++) {
    await writeSecret(`${key}.${i}`, text.slice(i * chunkSize, (i + 1) * chunkSize))
  }
  // A shorter value leaves older chunks behind; drop them before the manifest,
  // so a reader never sees a count that points at stale text.
  for (let i = count; ; i++) {
    if ((await readSecret(`${key}.${i}`)) == null) break
    await deleteSecret(`${key}.${i}`)
  }
  await writeSecret(key, String(count))
}

export async function deleteJSON(key: string): Promise<void> {
  const count = Number(await readSecret(key))
  await deleteSecret(key)
  if (!Number.isInteger(count) || count <= 0) return
  for (let i = 0; i < count; i++) await deleteSecret(`${key}.${i}`)
}
