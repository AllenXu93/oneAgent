import { Fragment, createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { router, useRootNavigationState } from 'expo-router'
import { Animated, AppState, Platform, Pressable, Text } from 'react-native'
import { FullWindowOverlay } from 'react-native-screens'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { X } from 'lucide-react-native'
import type { DevicePushToken, NotificationResponse } from 'expo-notifications'

import { assistantLabel, assistantFeed, assistantTarget, boundAssistant, type AssistantTarget } from '@/lib/assistantAlerts'
import { api, ApiError } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import {
  boundCompletionTarget, completionFeed, completionKey, completionRef, completionTarget, completionText,
  localCompletionTarget, shouldShowCompletion, visibleTurns,
  type Completion, type CompletionTarget,
} from '@/lib/completions'
import {
  clearCompletionPushes, notificationScope, pushBinding, readNotificationEnabled,
  readNotificationPreview, revokeDevice, saveNotificationPrefs, sendTestNotification, setupNotifications,
  showLocalCompletion, showLocalNotice, supportsPush, supportsSystem, syncDevice,
  type NotificationPrefs,
} from '@/lib/completionDevice'
import { readSecret, writeSecret } from '@/lib/storage'
import { usePopupEntry } from '@/lib/popupMotion'
import { useTheme } from '@/lib/theme'
import { loadRead } from '@/lib/unread'

type SettingsSnapshot = { enabled: boolean | null; preview: { scope: string; value: boolean } | null }
const initialSettings: SettingsSnapshot = { enabled: null, preview: null }

interface Controls {
  prefs: NotificationPrefs
  status: string
  change(prefs: NotificationPrefs): void
  test(): Promise<string>
}
const Settings = createContext<Controls | null>(null)
export const useNotificationSettings = () => useContext(Settings)!

const BannerOverlay = Platform.OS === 'ios' ? FullWindowOverlay : Fragment

function openTurn(target: CompletionTarget | AssistantTarget, scope: string) {
  if ('assistant_id' in target) {
    router.push({ pathname: '/assistant', params: {
      assistant_host: target.assistant_host, thread_id: target.assistant_id, assistant_scope: target.assistant_scope, notification_scope: scope,
    } })
    return
  }
  const ref = completionRef(target.session)
  if (ref) router.push({ pathname: '/session', params: { ...ref, turn_id: target.turn_id, status: target.status, notification_scope: scope } })
}

export function CompletionNotifications({ children }: { children: ReactNode }) {
  const { gateway, token, ready, changingConnection, isCurrentConnection, refreshDeviceNotice } = useAuth()
  const scope = useMemo(() => token ? notificationScope(gateway, token) : '', [gateway, token])
  const navigation = useRootNavigationState()
  const { c, reduceMotion } = useTheme()
  const insets = useSafeAreaInsets()
  const [active, setActive] = useState(AppState.currentState === 'active')
  const settings = useRef(initialSettings)
  const [preferences, setPreferences] = useState(initialSettings)
  const [status, setStatus] = useState({ scope: '', value: '仅 App 内' })
  const [deviceToken, setDeviceToken] = useState<DevicePushToken>()
  const lastTap = useRef<string | null>(null)
  const consumedTap = useRef<string | null>(null)
  const prompt = useRef(false)
  const prefsReady = preferences.enabled !== null && (!scope || preferences.preview?.scope === scope)
  const previewEnabled = useCallback(() => settings.current.preview?.scope === scope && settings.current.preview.value, [scope])
  const systemEnabled = useCallback(() => supportsSystem && !!scope && isCurrentConnection() && settings.current.enabled === true,
    [scope, isCurrentConnection])
  const updatePrefs = useCallback((patch: Partial<SettingsSnapshot>) => {
    settings.current = { ...settings.current, ...patch }
    setPreferences(settings.current)
  }, [])
  const [queue, setQueue] = useState<{ scope: string; items: Completion[] }>({ scope: '', items: [] })
  const banner = active && !changingConnection && scope && queue.scope === scope ? queue.items[0] : undefined
  const motion = usePopupEntry(!!banner, reduceMotion, -20, banner?.id)
  const [pending, setPending] = useState<{ target: CompletionTarget | AssistantTarget; scope: string; deviceId?: string; id: string } | null>(null)

  useEffect(() => {
    let live = true
    const sub = AppState.addEventListener('change', state => {
      setActive(state === 'active')
      // Banners are transient. The scoped feed owns the cursor and the
      // presentation history even when the screen is covered.
      if (state !== 'active') setQueue(current => ({ scope: current.scope, items: [] }))
    })
    void readNotificationEnabled().then(({ enabled, prompt: ask }) => {
      if (!live) return
      prompt.current = ask
      updatePrefs({ enabled })
    })
    return () => { live = false; sub.remove() }
  }, [updatePrefs])

  useEffect(() => {
    if (!scope || changingConnection) return
    let live = true
    void readNotificationPreview(scope).then(value => {
      if (live && isCurrentConnection()) updatePrefs({ preview: { scope, value } })
    })
    return () => { live = false }
  }, [scope, changingConnection, isCurrentConnection, updatePrefs])

  useEffect(() => {
    if (!ready || !prefsReady || changingConnection) return
    const key = 'oneagent.notifications.cursor.' + scope
    const restored = (scope ? readSecret(key) : Promise.resolve(null)).then(saved => completionFeed(Number(saved)))
    let stopped = false
    let busy = false
    const claimAssistant = assistantFeed()
    let inspectTray = true
    let lastSaved: number | undefined
    let sdk: Awaited<ReturnType<typeof setupNotifications>> | undefined
    let pendingReceipt: Promise<void> | undefined
    const subs: { remove(): void }[] = []
    const live = () => !stopped && isCurrentConnection()
    const canShow = () => live() && systemEnabled()

    async function reconcileTray(feed: Awaited<typeof restored>) {
      const native = sdk
      if (!inspectTray || !native) return
      inspectTray = false
      try {
        const [tray, deviceId] = await Promise.all([native.getPresentedNotificationsAsync(), pushBinding(scope)])
        if (!live()) return
        const keys = new Set<string>()
        for (const notification of tray) {
          const { content, identifier } = notification.request
          if (assistantTarget(content.data)) {
            const alert = boundAssistant(content.data, scope, deviceId)
            if (!alert || !canShow() || (content.body && !previewEnabled())) {
              void native.dismissNotificationAsync(identifier).catch(() => {})
            } else claimAssistant(alert, scope)
            continue
          }
          const local = localCompletionTarget(content.data, scope)
          const target = local ?? boundCompletionTarget(content.data, deviceId)
          const hasPreview = local ? content.title !== completionText(local) : !!content.body
          if (!target || !canShow() || (hasPreview && !previewEnabled())) {
            if (completionTarget(content.data)) void native.dismissNotificationAsync(identifier).catch(() => {})
            continue
          }
          feed.claimPresentation(target)
          keys.add(completionKey(target))
        }
        if (keys.size) {
          setQueue(current => current.scope === scope
            ? { scope, items: current.items.filter(item => !keys.has(completionKey(item))) }
            : current)
        }
      } catch { /* Polling remains available when the tray cannot be read. */ }
    }

    // Expo handles delivery for registered devices. Without a push binding,
    // use the scoped journal only while the app is in the foreground.
    let checking = false
    let retryAfter = 0
    const cursors = new Map<string, { scope: string; after: number }>()
    async function checkHost(host: string) {
      const alertKey = 'oneagent.assistant.cursor.' + scope + (host ? '.' + host : '')
      let cursor = cursors.get(host)
      if (!cursor) {
        const raw = await readSecret(alertKey)
        const saved = raw && JSON.parse(raw)
        cursor = saved && typeof saved.scope === 'string' && Number.isSafeInteger(saved.after)
          ? { scope: saved.scope, after: saved.after } : { scope: '', after: 0 }
      }
      if (!canShow()) return
      const { alerts, enabled } = await api.assistant(gateway, token, { op: 'notifications', host_id: host, ...cursor })
      if (!alerts || !enabled || !canShow() || AppState.currentState !== 'active' || await pushBinding(scope)) return
      if (cursor.scope === alerts.scope) {
        for (const item of alerts.items) {
          if (item.id <= cursor.after || item.id > alerts.next) continue
          const alert = assistantTarget({ assistant_id: item.thread, assistant_scope: alerts.scope,
            assistant_host: host || undefined, alert_kind: item.kind, alert_id: String(item.id) })
          if (!alert) continue
          await showLocalNotice(alert, scope, () => assistantLabel(alert),
            () => canShow() && AppState.currentState === 'active' ? {} : undefined)
        }
      }
      if (canShow() && (cursor.after !== alerts.next || cursor.scope !== alerts.scope)) {
        const next = { scope: alerts.scope, after: alerts.next }
        cursors.set(host, next)
        await writeSecret(alertKey, JSON.stringify(next))
      }
    }
    async function checkAssistant() {
      if (!scope || !sdk || !canShow() || checking || Date.now() < retryAfter || AppState.currentState !== 'active') return
      checking = true
      try {
        if (await pushBinding(scope)) return
        const directory = await api.assistant(gateway, token, { op: 'hosts' }).catch(e => {
          if (e instanceof ApiError && e.status === 404) return { legacy: true, hosts: [] }
          throw e
        })
        const ids = (directory.hosts || []).map(h => h.id)
        if (directory.legacy) ids.push('')
        await Promise.allSettled(ids.map(checkHost))
      } catch (e) {
        retryAfter = Date.now() + (e instanceof ApiError && [403, 404].includes(e.status) ? 300000 : 30000)
      } finally {
        checking = false
      }
    }

    async function poll() {
      if (busy || !live() || AppState.currentState !== 'active') return
      busy = true
      void checkAssistant()
      try {
        const feed = await restored
        if (!live()) return
        // Remove stale OS entries without depending on gateway availability.
        await reconcileTray(feed)
        if (!scope) return
        let more: boolean
        do {
          if (!live() || AppState.currentState !== 'active') return
          const page = await api.completions(gateway, token, feed.after, 100)
          if (!live() || AppState.currentState !== 'active') return
          await reconcileTray(feed)
          const read = await loadRead(scope)
          await pendingReceipt
          if (!live() || AppState.currentState !== 'active') return
          const batch = feed.consume(page, 100)
          more = batch.more
          const visible = visibleTurns.current?.scope === scope ? visibleTurns.current : null
          const display = batch.events.filter(item =>
            feed.claimPresentation(item) && shouldShowCompletion(item, visible, read.completionAt?.[item.session]))
          if (display.length) {
            // Completions are the page's own events here; a local banner is
            // the system notification, so the queue only handles fallback.
            const missed: Completion[] = []
            for (const item of display) {
              if (!canShow()) { missed.push(item); continue }
              const shown = await showLocalCompletion(item, scope, () => canShow() && AppState.currentState === 'active'
                ? { previewTitle: previewEnabled() ? item.title : undefined }
                : undefined)
                .catch(() => false)
              if (!shown) missed.push(item)
            }
            if (!live() || AppState.currentState !== 'active') return
            if (missed.length) {
              setQueue(current => ({ scope, items: [...(current.scope === scope ? current.items : []), ...missed] }))
            }
          }
          if (page.next !== lastSaved) {
            await writeSecret(key, String(page.next))
            lastSaved = page.next
          }
        } while (more)
      } catch { /* The next poll resumes the same cursor. */ }
      finally { busy = false }
    }

    if (supportsSystem) {
      void setupNotifications(async (data, content) => {
        if (!canShow()) return false
        if (assistantTarget(data)) {
          const bound = boundAssistant(data, scope) ?? boundAssistant(data, scope, await pushBinding(scope).catch(() => undefined))
          return canShow() && !!bound && (previewEnabled() || !content.body) && claimAssistant(bound, scope)
        }
        // A local banner was already claimed by the poll that scheduled it.
        const local = localCompletionTarget(data, scope)
        if (local) return previewEnabled() || content.title === completionText(local)
        try {
          const [feed, deviceId] = await Promise.all([restored, pushBinding(scope)])
          const target = boundCompletionTarget(data, deviceId)
          return canShow() && !!target && (previewEnabled() || !content.body) && feed.claimPresentation(target)
        } catch {
          return false
        }
      }).then(native => {
        if (!live()) return
        sdk = native
        function receive(response: NotificationResponse | null) {
          if (!live() || !response || response.actionIdentifier !== native.DEFAULT_ACTION_IDENTIFIER) return
          const { content, identifier } = response.notification.request
          native.clearLastNotificationResponse()
          if (!canShow() || (!assistantTarget(content.data) && !completionTarget(content.data)) || lastTap.current === identifier) return
          lastTap.current = identifier
          void native.dismissNotificationAsync(identifier).catch(() => {})

          pendingReceipt = (async () => {
            if (assistantTarget(content.data)) {
              const local = boundAssistant(content.data, scope)
              const deviceId = local ? undefined : await pushBinding(scope).catch(() => undefined)
              const alert = local ?? boundAssistant(content.data, scope, deviceId)
              if (!alert || !canShow() || lastTap.current !== identifier) return
              claimAssistant(alert, scope)
              setPending({ target: alert, scope, deviceId, id: identifier })
              return
            }
            const local = localCompletionTarget(content.data, scope)
            const deviceId = local ? undefined : await pushBinding(scope).catch(() => undefined)
            const target = local ?? boundCompletionTarget(content.data, deviceId)
            if (!target || (!local && !deviceId) || !canShow() || lastTap.current !== identifier) return
            const feed = await restored
            if (!canShow() || lastTap.current !== identifier) return
            feed.claimPresentation(target)
            setQueue(current => current.scope === scope
              ? { scope, items: current.items.filter(item => completionKey(item) !== completionKey(target)) }
              : current)
            setPending({ target, scope, deviceId, id: identifier })
          })()
        }
        subs.push(native.addNotificationResponseReceivedListener(receive))
        subs.push(native.addNotificationReceivedListener(notification => {
          const { content, identifier } = notification.request
          if (!completionTarget(content.data) || localCompletionTarget(content.data, scope)) return
          void pushBinding(scope).catch(() => undefined).then(deviceId => {
            if (!live()) return
            if (canShow() && boundCompletionTarget(content.data, deviceId)) void poll()
            else void native.dismissNotificationAsync(identifier).catch(() => {})
          })
        }))
        if (supportsPush) subs.push(native.addPushTokenListener(setDeviceToken))
        receive(native.getLastNotificationResponse())
        void poll()
      }).catch(() => {
        if (live()) setStatus({ scope, value: '此构建仅支持 App 内提醒' })
        void poll()
      })
    } else {
      void poll()
    }

    const timer = setInterval(poll, 5000)
    const appState = AppState.addEventListener('change', state => {
      if (state !== 'active') return
      inspectTray = true
      void poll()
    })
    return () => {
      stopped = true
      clearInterval(timer)
      appState.remove()
      subs.forEach(sub => sub.remove())
    }
  }, [gateway, token, scope, ready, prefsReady, changingConnection, isCurrentConnection, systemEnabled, previewEnabled])

  const dismiss = useCallback(() => {
    if (!banner) return
    setQueue(current => current.scope === scope
      ? { scope, items: current.items.filter(item => item.id !== banner.id) }
      : current)
  }, [banner, scope])
  useEffect(() => {
    if (!banner) return
    const timer = setTimeout(dismiss, 4500)
    return () => clearTimeout(timer)
  }, [banner, dismiss])

  useEffect(() => {
    if (!changingConnection) return
    lastTap.current = null
    consumedTap.current = null
    queueMicrotask(() => {
      setPending(null)
      setQueue({ scope: '', items: [] })
    })
  }, [changingConnection])

  useEffect(() => {
    if (!pending || consumedTap.current === pending.id || pending.scope !== scope || !systemEnabled() ||
      changingConnection || !active || !ready || !navigation?.key) return
    let live = true
    const open = (bound: boolean) => {
      if (!live || !systemEnabled()) return
      consumedTap.current = pending.id
      if (bound) openTurn(pending.target, scope)
      setPending(current => current?.id === pending.id ? null : current)
    }
    if (!pending.deviceId) {
      open(true)
      return () => { live = false }
    }
    void pushBinding(scope).catch(() => undefined).then(deviceId => open(deviceId === pending.deviceId))
    return () => { live = false }
  }, [pending, active, ready, navigation?.key, scope, changingConnection, systemEnabled])

  useEffect(() => {
    if (!prefsReady || !token || !active || changingConnection) return
    const prefs = { enabled: preferences.enabled === true, preview: previewEnabled() === true }
    let live = true
    let retry: ReturnType<typeof setTimeout>
    const current = () => live && isCurrentConnection() && settings.current.enabled === prefs.enabled &&
      previewEnabled() === prefs.preview
    const sync = async () => {
      const ask = prompt.current
      prompt.current = false
      try {
        const next = await syncDevice(gateway, token, prefs, ask, current, deviceToken)
        if (current()) setStatus({ scope, value: next })
        await refreshDeviceNotice()
      } catch {
        if (current()) {
          setStatus({ scope, value: '设备设置待同步' })
          void refreshDeviceNotice().catch(() => {})
          retry = setTimeout(sync, 30000)
        }
      }
    }
    void sync()
    return () => { live = false; clearTimeout(retry) }
  }, [gateway, token, scope, prefsReady, preferences, active, deviceToken, changingConnection, isCurrentConnection, previewEnabled, refreshDeviceNotice])

  function change(next: NotificationPrefs) {
    if (!scope || !prefsReady || !isCurrentConnection()) return
    const wasEnabled = settings.current.enabled === true
    const wasPreviewing = previewEnabled()
    prompt.current = next.enabled && !wasEnabled
    updatePrefs({ enabled: next.enabled, preview: { scope, value: next.preview } })
    if ((wasEnabled && !next.enabled) || (wasPreviewing && !next.preview)) void clearCompletionPushes()
    if (wasEnabled && !next.enabled) void revokeDevice(gateway, token).catch(() => {}).then(refreshDeviceNotice).catch(() => {})
    void saveNotificationPrefs(scope, next).catch(() => {
      if (isCurrentConnection()) setStatus({ scope, value: '无法保存通知偏好' })
    })
  }

  return (
    <Settings.Provider value={{
      prefs: { enabled: preferences.enabled === true, preview: preferences.preview?.scope === scope && preferences.preview.value },
      status: status.scope === scope ? status.value : '仅 App 内',
      change,
      test: () => sendTestNotification(systemEnabled),
    }}>
      {children}
      {banner && (
        <BannerOverlay>
          <Animated.View
            style={[motion, {
              position: 'absolute', top: insets.top + 4, left: 12, right: 12,
              flexDirection: 'row', alignItems: 'center', gap: 4,
              paddingLeft: 16, paddingRight: 6, paddingVertical: 5,
              backgroundColor: c.surface,
              borderWidth: 1, borderColor: c.border, borderRadius: 12, elevation: 5,
            }]}
          >
            <Pressable
              accessibilityRole="button"
              accessibilityHint="查看本轮回复"
              onPress={() => {
                if (!isCurrentConnection()) return
                dismiss()
                openTurn(banner, scope)
              }}
              style={{ flex: 1, paddingVertical: 6 }}
            >
              <Text numberOfLines={1} style={{ color: banner.status === 'failed' ? c.danger : c.text }}>
                {completionText(banner, preferences.preview?.scope === scope && preferences.preview.value ? banner.title : undefined)}
              </Text>
            </Pressable>
            <Pressable
              onPress={dismiss}
              hitSlop={10}
              accessibilityRole="button"
              accessibilityLabel="关闭提示"
              style={{ width: 34, height: 34, alignItems: 'center', justifyContent: 'center' }}
            >
              <X size={16} color={c.muted} strokeWidth={1.9} />
            </Pressable>
          </Animated.View>
        </BannerOverlay>
      )}
    </Settings.Provider>
  )
}

export { supportsPush, supportsSystem }
