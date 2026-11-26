import type { DevicePushToken } from 'expo-notifications'
import { uuid } from 'expo'
import Constants, { ExecutionEnvironment } from 'expo-constants'
import { Platform } from 'react-native'

import { api } from './api'
import { completionText, type CompletionTarget, type DeviceRegistration } from './completions'
import { deleteSecret, readSecret, writeSecret } from './storage'

const projectId = Constants.expoConfig?.extra?.eas?.projectId ?? Constants.easConfig?.projectId
// Local notifications need no gateway project or push token; they only cover
// the turns the running app polls for.
export const supportsSystem = Platform.OS === 'ios' || Platform.OS === 'android'
export const supportsPush = supportsSystem &&
  Constants.executionEnvironment !== ExecutionEnvironment.StoreClient &&
  typeof projectId === 'string' && !!projectId.trim()

// Never send a former gateway's token or registration to a different owner.
export function notificationScope(gateway: string, token: string) {
  return uuid.v5(JSON.stringify([gateway, token]), uuid.namespace.url)
}
const registrationKey = (scope: string) => 'oneagent.notifications.registration.' + scope
const revocationsKey = 'oneagent.notifications.revocations'

interface StoredRegistration extends DeviceRegistration {
  phase?: 'registering' | 'active' | 'revoking'
}
// Expo's Android presenter uses this channel for push payloads without an
// explicit channelId. Create it silently before registering this device.
const channelId = 'expo_notifications_fallback_notification_channel'

const notifications = () => import('expo-notifications')

export async function clearCompletionPushes() {
  if (!supportsSystem) return
  try {
    const sdk = await notifications()
    try {
      sdk.clearLastNotificationResponse()
    } finally {
      // Completion notifications are currently this app's only system notifications.
      await sdk.dismissAllNotificationsAsync()
    }
  } catch { /* Credentials can change even when the native module is unavailable. */ }
}

export async function setupNotifications(show: (data: unknown) => Promise<boolean>) {
  const sdk = await notifications()
  sdk.setNotificationHandler({
    handleNotification: async notification => {
      const visible = await show(notification.request.content.data)
      return { shouldShowBanner: visible, shouldShowList: visible, shouldPlaySound: false, shouldSetBadge: false }
    },
  })
  return sdk
}

// sendTestNotification asks for the system permission if it can, then posts a
// local notification. Settings uses it to prove the whole path works without
// waiting for a turn to finish.
export async function sendTestNotification(): Promise<string> {
  if (!supportsSystem) return '此平台不支持系统通知'
  const sdk = await notifications()
  if (Platform.OS === 'android') {
    await sdk.setNotificationChannelAsync(channelId, {
      name: '任务完成与失败', importance: sdk.AndroidImportance.DEFAULT, sound: null,
      enableVibrate: false, lockscreenVisibility: sdk.AndroidNotificationVisibility.PRIVATE,
    })
  }
  let permission = await sdk.getPermissionsAsync()
  const allowed = () => permission.granted || permission.ios?.status === sdk.IosAuthorizationStatus.PROVISIONAL
  if (!allowed() && permission.canAskAgain) {
    permission = await sdk.requestPermissionsAsync({ ios: { allowAlert: true, allowSound: false, allowBadge: false } })
  }
  if (!allowed()) return '系统权限未开启'
  await sdk.scheduleNotificationAsync({
    content: {
      title: 'oneAgent · 测试通知',
      body: '系统通知已开启，任务完成和失败会在这里提醒你。',
      sound: false,
    },
    trigger: null,
  })
  return '已发送，请查看通知中心'
}

// The page the app polls for is the source for local banners; a push for the
// same turn arrives with the device binding instead.
export async function showLocalCompletion(target: CompletionTarget, scope: string, previewTitle?: string) {
  const sdk = await notifications()
  const permission = await sdk.getPermissionsAsync()
  if (!permission.granted && permission.ios?.status !== sdk.IosAuthorizationStatus.PROVISIONAL) return false
  await sdk.scheduleNotificationAsync({
    content: {
      title: completionText(target, previewTitle),
      data: { ...target, local_scope: scope },
      sound: false,
    },
    trigger: null,
  })
  return true
}

async function readRegistration(scope: string): Promise<StoredRegistration | null> {
  const raw = await readSecret(registrationKey(scope))
  return raw ? JSON.parse(raw) as StoredRegistration : null
}

export async function pushBinding(scope: string) {
  if (!scope) return undefined
  const registration = await readRegistration(scope)
  return registration?.phase === 'active' ? registration.device_id : undefined
}

async function pendingRevocations(): Promise<string[]> {
  return JSON.parse(await readSecret(revocationsKey) ?? '[]') as string[]
}

export async function hasPendingRevocation() {
  return (await pendingRevocations()).length > 0
}

async function markRevocation(scope: string, pending: boolean) {
  const scopes = new Set(await pendingRevocations())
  if (pending) scopes.add(scope)
  else scopes.delete(scope)
  await writeSecret(revocationsKey, JSON.stringify([...scopes]))
}

// Serialize token rollover, preference changes and credential replacement so
// a late POST cannot undo a DELETE sent with the outgoing bearer.
let writing = Promise.resolve()
function serialize<T>(work: () => Promise<T>) {
  const next = writing.then(work)
  writing = next.then(() => {}, () => {})
  return next
}

async function removeDevice(gateway: string, token: string) {
  const scope = notificationScope(gateway, token)
  const previous = await readRegistration(scope)
  if (!previous) return
  const { device_id, push_token, preview_titles } = previous
  const device = { device_id, push_token, preview_titles }
  await writeSecret(registrationKey(scope), JSON.stringify({ ...device, phase: 'revoking' }))
  await markRevocation(scope, true)
  await api.device(gateway, token, 'DELETE', device)
  await markRevocation(scope, false)
  await deleteSecret(registrationKey(scope))
}

let generation = 0
export function revokeDevice(gateway: string, token: string) {
  generation++
  return serialize(() => removeDevice(gateway, token))
}

export interface NotificationPrefs { enabled: boolean; preview: boolean }

export async function syncDevice(
  gateway: string, token: string, prefs: NotificationPrefs, prompt: boolean,
  live: () => boolean, devicePushToken?: DevicePushToken,
) {
  const started = generation
  const current = () => live() && generation === started
  if (!current()) return ''
  const remove = () => serialize(() => current() ? removeDevice(gateway, token) : Promise.resolve())
  if (!prefs.enabled || !supportsSystem) {
    await remove()
    return '仅 App 内'
  }
  const sdk = await notifications()
  if (Platform.OS === 'android') {
    await sdk.setNotificationChannelAsync(channelId, {
      name: '任务完成与失败', importance: sdk.AndroidImportance.DEFAULT, sound: null,
      enableVibrate: false, lockscreenVisibility: sdk.AndroidNotificationVisibility.PRIVATE,
    })
  }
  if (!current()) return ''
  let permission = await sdk.getPermissionsAsync()
  const allowed = () => permission.granted || permission.ios?.status === sdk.IosAuthorizationStatus.PROVISIONAL
  if (!allowed() && permission.canAskAgain && prompt && current()) {
    permission = await sdk.requestPermissionsAsync({ ios: { allowAlert: true, allowSound: false, allowBadge: false } })
  }
  if (!current()) return ''
  if (!allowed()) {
    await remove()
    return '系统权限未开启'
  }
  if (!supportsPush) {
    // Without an Expo project there is nothing to register; local banners
    // still cover turns the app itself polls for.
    await remove()
    return '系统通知已开启（前台）'
  }
  const pushToken = (await sdk.getExpoPushTokenAsync({ projectId, devicePushToken })).data
  if (!current()) return ''
  return serialize(async () => {
    if (!current()) return ''
    const scope = notificationScope(gateway, token)
    let previous = await readRegistration(scope)
    if (previous && (!previous.phase || previous.phase === 'revoking')) {
      await removeDevice(gateway, token)
      previous = null
    }
    if (!current()) return ''
    const device = { device_id: previous?.device_id ?? uuid.v4(), push_token: pushToken, preview_titles: prefs.preview }
    // Persist before sending: a lost HTTP response can still mean the gateway
    // registered this installation, and a later opt-out must revoke it.
    const phase = previous?.phase === 'active' ? 'active' : 'registering'
    await writeSecret(registrationKey(scope), JSON.stringify({ ...device, phase }))
    await api.device(gateway, token, 'POST', device)
    await writeSecret(registrationKey(scope), JSON.stringify({ ...device, phase: 'active' }))
    return '系统通知已开启'
  })
}
