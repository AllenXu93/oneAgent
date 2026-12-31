import { Buffer } from 'node:buffer'
import { randomUUID } from 'node:crypto'

// Native boundaries only. The tests exercise the real API and SecureStore adapters.
export const Platform = { OS: 'android' }
export const AppState = { currentState: 'active' }
export const ExecutionEnvironment = { StoreClient: 'storeClient' }
export default { expoConfig: { extra: { eas: { projectId: 'mock-project' } } } }
export const uuid = { v4: randomUUID, v5: name => Buffer.from(name).toString('hex'), namespace: { url: 'url' } }

export const secrets = new Map()
export const getItemAsync = key => secrets.get(key) ?? null
export const setItemAsync = (key, value) => secrets.set(key, value)
export const deleteItemAsync = key => secrets.delete(key)

export const calls = []
export const permission = { granted: false, canAskAgain: true }
export const AndroidImportance = { DEFAULT: 3 }
export const AndroidNotificationVisibility = { PRIVATE: 0 }
export const IosAuthorizationStatus = { PROVISIONAL: 3 }
export const setNotificationChannelAsync = (...args) => calls.push(['channel', ...args])
export const getPermissionsAsync = () => { calls.push(['permission']); return permission }
export const requestPermissionsAsync = options => {
  calls.push(['prompt', options])
  return { granted: true }
}
export const getExpoPushTokenAsync = options => {
  calls.push(['token', options])
  return { data: options.devicePushToken?.data ?? 'mock-push-token' }
}
export let handler
export const setNotificationHandler = next => { handler = next }

export const scheduleNotificationAsync = async options => {
  calls.push(['schedule', options])
  return 'mock-notification-id'
}
export const clearLastNotificationResponse = () => calls.push(['clear-response'])
export const dismissAllNotificationsAsync = async () => { calls.push(['clear-tray']) }
export const dismissNotificationAsync = async id => calls.push(['dismiss', id])
export const cancelScheduledNotificationAsync = async id => calls.push(['cancel', id])
