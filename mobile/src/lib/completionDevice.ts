import type { DevicePushToken, NotificationContent } from 'expo-notifications'
import { uuid } from 'expo'
import Constants, { ExecutionEnvironment } from 'expo-constants'
import { Platform } from 'react-native'

import { api } from './api'
import { completionTarget, completionText, type CompletionTarget, type DeviceRegistration } from './completions'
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
const prefsKey = 'oneagent.notifications.preferences'
const previewKey = (scope: string) => 'oneagent.notifications.preview.' + scope

interface StoredRegistration extends DeviceRegistration {
  phase?: 'registering' | 'active' | 'revoking'
}
// Expo's Android presenter uses this channel for push payloads without an
// explicit channelId. Create it silently before registering this device.
const channelId = 'expo_notifications_fallback_notification_channel'

const notifications = () => import('expo-notifications')
let pendingTest: { id: string; allowed: () => boolean } | undefined

export async function clearCompletionPushes() {
  pendingTest = undefined
  if (!supportsSystem) return
  try {
    const sdk = await notifications()
    try {
      sdk.clearLastNotificationResponse()
    } finally {
      // Remove both session and assistant notifications when changing connections.
      await sdk.dismissAllNotificationsAsync()
    }
  } catch { /* Credentials can change even when the native module is unavailable. */ }
}

export async function setupNotifications(show: (data: unknown, content: NotificationContent) => Promise<boolean>) {
  const sdk = await notifications()
  sdk.setNotificationHandler({
    handleNotification: async notification => {
      const { identifier, content } = notification.request
      const test = pendingTest?.id === identifier ? pendingTest : undefined
      if (test) pendingTest = undefined
      const visible = test ? test.allowed() : await show(content.data, content)
      return { shouldShowBanner: visible, shouldShowList: visible, shouldPlaySound: false, shouldSetBadge: false }
    },
  })
  return sdk
}

// sendTestNotification asks for the system permission if it can, then posts a
// local notification. Settings uses it to prove the whole path works without
// waiting for a turn to finish.
export async function sendTestNotification(current: () => boolean): Promise<string> {
  if (!supportsSystem) return '此平台不支持系统通知'
  const disabled = '系统通知已关闭或连接已经更改'
  if (!current()) return disabled
  const sdk = await notifications()
  if (Platform.OS === 'android') {
    await sdk.setNotificationChannelAsync(channelId, {
      name: '任务完成与失败', importance: sdk.AndroidImportance.DEFAULT, sound: null,
      enableVibrate: false, lockscreenVisibility: sdk.AndroidNotificationVisibility.PRIVATE,
    })
  }
  let permission = await sdk.getPermissionsAsync()
  const allowed = () => permission.granted || permission.ios?.status === sdk.IosAuthorizationStatus.PROVISIONAL
  if (!allowed() && permission.canAskAgain && current()) {
    permission = await sdk.requestPermissionsAsync({ ios: { allowAlert: true, allowSound: false, allowBadge: false } })
  }
  if (!current()) return disabled
  if (!allowed()) return '系统权限未开启'
  const test = { id: uuid.v4(), allowed: current }
  pendingTest = test
  let identifier: string
  try {
    identifier = await sdk.scheduleNotificationAsync({
      identifier: test.id,
      content: {
        title: 'oneAgent · 测试通知',
        body: '这条通知由本机发出，仅验证系统通知权限。',
        sound: false,
      },
      trigger: null,
    })
  } catch (error) {
    if (pendingTest === test) pendingTest = undefined
    throw error
  }
  if (!current()) {
    await discardScheduled(sdk, identifier)
    return disabled
  }
  return '已发送，请查看通知中心'
}

async function discardScheduled(sdk: Awaited<ReturnType<typeof notifications>>, identifier: string) {
  await Promise.allSettled([
    sdk.cancelScheduledNotificationAsync(identifier),
    sdk.dismissNotificationAsync(identifier),
  ])
}

// The page the app polls for is the source for local banners; a push for the
// same turn arrives with the device binding instead.
export async function showLocalCompletion(
  target: CompletionTarget, scope: string, current: () => { previewTitle?: string } | undefined,
) {
  const payload = completionTarget(target)
  if (!payload) return false
  return showLocalNotice({ ...payload }, scope, preview => completionText(payload, preview), current)
}

export async function showLocalNotice(
  payload: Record<string, unknown>, scope: string, title: (preview?: string) => string,
  current: () => { previewTitle?: string } | undefined,
) {
  if (!supportsSystem || !scope || !current()) return false
  const sdk = await notifications()
  const permission = await sdk.getPermissionsAsync()
  const settings = current()
  if (!settings || (!permission.granted && permission.ios?.status !== sdk.IosAuthorizationStatus.PROVISIONAL)) return false
  const identifier = await sdk.scheduleNotificationAsync({
    content: {
      title: title(settings.previewTitle),
      data: { ...payload, local_scope: scope },
      sound: false,
    },
    trigger: null,
  })
  const latest = current()
  if (!latest || latest.previewTitle !== settings.previewTitle) {
    await discardScheduled(sdk, identifier)
    return false
  }
  return true
}

async function readRegistration(scope: string): Promise<StoredRegistration | null> {
  const raw = await readSecret(registrationKey(scope), true)
  return raw ? JSON.parse(raw) as StoredRegistration : null
}

const blockedBindings = new Set<string>()

function pausePushBinding(scope: string) {
  if (scope) blockedBindings.add(scope)
}

export async function pushBinding(scope: string) {
  if (!scope || blockedBindings.has(scope)) return undefined
  const [registration, pending] = await Promise.all([readRegistration(scope), pendingRevocations()])
  return !blockedBindings.has(scope) && !pending.includes(scope) && registration?.phase === 'active'
    ? registration.device_id : undefined
}

async function pendingRevocations(): Promise<string[]> {
  const scopes: unknown = JSON.parse(await readSecret(revocationsKey, true) ?? '[]')
  if (!Array.isArray(scopes) || !scopes.every(scope => typeof scope === 'string')) {
    throw new Error('无法读取待撤销的设备')
  }
  return scopes
}

export async function hasPendingRevocation() {
  return (await pendingRevocations()).length > 0
}

let writingRevocations = Promise.resolve()

function markRevocation(scope: string, pending: boolean) {
  const next = writingRevocations.then(async () => {
    const scopes = new Set(await pendingRevocations())
    if (pending === scopes.has(scope)) return
    if (pending) scopes.add(scope)
    else scopes.delete(scope)
    await writeSecret(revocationsKey, JSON.stringify([...scopes]))
  })
  writingRevocations = next.catch(() => {})
  return next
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
  if (!previous) {
    await markRevocation(scope, false)
    return
  }
  const { device_id, push_token, preview_titles } = previous
  const device = { device_id, push_token, preview_titles }
  await writeSecret(registrationKey(scope), JSON.stringify({ ...device, phase: 'revoking' }))
  await markRevocation(scope, true)
  await api.device(gateway, token, 'DELETE', device)
  await deleteSecret(registrationKey(scope), true)
  await markRevocation(scope, false)
}

let generation = 0
export function beginDeviceRevocation(gateway: string, token: string) {
  const scope = notificationScope(gateway, token)
  generation++
  pausePushBinding(scope)
  // Record the outgoing binding even when its POST is still awaiting a reply.
  const recorded = readRegistration(scope).then(registration =>
    registration ? markRevocation(scope, true) : undefined,
  )
  const done = serialize(async () => {
    await recorded.catch(() => {})
    await removeDevice(gateway, token)
  })
  return { recorded, done }
}

export function revokeDevice(gateway: string, token: string) {
  return beginDeviceRevocation(gateway, token).done
}

export interface NotificationPrefs { enabled: boolean; preview: boolean }

let writingPrefs = Promise.resolve()

export async function readNotificationEnabled() {
  try {
    const raw = await readSecret(prefsKey, true)
    if (!raw) return { enabled: true, prompt: true }
    return { enabled: JSON.parse(raw)?.enabled === true, prompt: false }
  } catch {
    return { enabled: false, prompt: false }
  }
}

export async function readNotificationPreview(scope: string) {
  await writingPrefs
  return !!scope && (await readSecret(previewKey(scope))) === 'true'
}

export function saveNotificationPrefs(scope: string, value: NotificationPrefs) {
  const next = writingPrefs.then(async () => {
    await writeSecret(prefsKey, JSON.stringify({ enabled: value.enabled }))
    await writeSecret(previewKey(scope), String(value.preview))
  })
  writingPrefs = next.catch(() => {})
  return next
}

export async function syncDevice(
  gateway: string, token: string, prefs: NotificationPrefs, prompt: boolean,
  live: () => boolean, devicePushToken?: DevicePushToken,
) {
  const started = generation
  const current = () => live() && generation === started
  if (!current()) return ''
  const remove = () => serialize(() => current() ? removeDevice(gateway, token) : Promise.resolve())
  if (!prefs.enabled || !supportsSystem) {
    pausePushBinding(notificationScope(gateway, token))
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
    return '仅前台 · 此版本未配置推送'
  }
  const pushToken = (await sdk.getExpoPushTokenAsync({ projectId, devicePushToken })).data
  if (!current()) return ''
  return serialize(async () => {
    if (!current()) return ''
    const scope = notificationScope(gateway, token)
    let previous = await readRegistration(scope)
    const pending = await pendingRevocations()
    if (pending.includes(scope) || (previous && (!previous.phase || previous.phase === 'revoking'))) {
      await removeDevice(gateway, token)
      previous = null
    }
    if (!current()) return ''
    const device = { device_id: previous?.device_id ?? uuid.v4(), push_token: pushToken, preview_titles: prefs.preview }
    // Persist before sending: a lost HTTP response can still mean the gateway
    // registered this installation, and a later opt-out must revoke it.
    const phase = previous?.phase === 'active' ? 'active' : 'registering'
    await writeSecret(registrationKey(scope), JSON.stringify({ ...device, phase }))
    if (!current()) return ''
    await api.device(gateway, token, 'POST', device)
    await writeSecret(registrationKey(scope), JSON.stringify({ ...device, phase: 'active' }))
    if (current()) blockedBindings.delete(scope)
    return '已向网关注册推送'
  })
}
