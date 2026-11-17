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
