import { Fragment, createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { router, useRootNavigationState } from 'expo-router'
import { AppState, Platform, Pressable, Text, View } from 'react-native'
import { FullWindowOverlay } from 'react-native-screens'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { X } from 'lucide-react-native'
import type { DevicePushToken, NotificationResponse } from 'expo-notifications'

import { api } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import {
  boundCompletionTarget, completionFeed, completionKey, completionRef, completionTarget, completionText,
  localCompletionTarget, shouldShowCompletion, visibleTurns,
  type Completion, type CompletionTarget,
} from '@/lib/completions'
import {
  notificationScope, pushBinding, setupNotifications, showLocalCompletion, supportsPush, supportsSystem, syncDevice,
  type NotificationPrefs,
} from '@/lib/completionDevice'
import { readSecret, writeSecret } from '@/lib/storage'
import { useTheme } from '@/lib/theme'
import { loadRead } from '@/lib/unread'

const prefsKey = 'oneagent.notifications.preferences'
// A remote-control app is useful only when a finished turn reaches the phone,
// so system notifications start on. Titles stay private until asked for.
const defaults: NotificationPrefs = { enabled: true, preview: false }

interface Controls {
  prefs: NotificationPrefs
  status: string
  change(prefs: NotificationPrefs): void
}
const Settings = createContext<Controls | null>(null)
export const useNotificationSettings = () => useContext(Settings)!

const BannerOverlay = Platform.OS === 'ios' ? FullWindowOverlay : Fragment

function openTurn(target: CompletionTarget, scope: string) {
  const ref = completionRef(target.session)
  if (ref) router.push({ pathname: '/session', params: { ...ref, turn_id: target.turn_id, status: target.status, notification_scope: scope } })
}

export function CompletionNotifications({ children }: { children: ReactNode }) {
  const { gateway, token, ready, changingConnection, refreshDeviceNotice } = useAuth()
  const scope = useMemo(() => token ? notificationScope(gateway, token) : '', [gateway, token])
  const navigation = useRootNavigationState()
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const [active, setActive] = useState(AppState.currentState === 'active')
  const [prefs, setPrefs] = useState<NotificationPrefs | null>(null)
  const [status, setStatus] = useState('仅 App 内')
  const [deviceToken, setDeviceToken] = useState<DevicePushToken>()
  const lastTap = useRef<string | null>(null)
  const consumedTap = useRef<string | null>(null)
  const prompt = useRef(false)
  // The polling effect outlives permission and preference changes.
  const system = useRef(false)
  const preview = useRef(false)
  const [queue, setQueue] = useState<{ scope: string; items: Completion[] }>({ scope: '', items: [] })
  const banner = active && !changingConnection && scope && queue.scope === scope ? queue.items[0] : undefined
  const [pending, setPending] = useState<{ target: CompletionTarget; scope: string; deviceId?: string; id: string } | null>(null)

  useEffect(() => {
    const sub = AppState.addEventListener('change', state => {
      setActive(state === 'active')
      // Banners are transient. The scoped feed owns the cursor and the
      // presentation history even when the screen is covered.
      if (state !== 'active') setQueue(current => ({ scope: current.scope, items: [] }))
    })
    void readSecret(prefsKey).then(raw => {
      let value = defaults
      let saved = false
      try {
        if (raw) {
          const parsed = JSON.parse(raw)
          value = { enabled: parsed.enabled === true, preview: parsed.preview === true }
          saved = true
        }
      } catch { /* A fresh installation uses private previews. */ }
      // No stored preference means this is the first launch with notifications
      // on: ask for the permission now rather than waiting for a toggle the
      // user may never find.
      if (!saved && value.enabled) prompt.current = true
      preview.current = value.preview
      setPrefs(value)
    })
    return () => sub.remove()
  }, [])

  useEffect(() => {
    if (!ready || changingConnection) return
    const key = 'oneagent.notifications.cursor.' + scope
    const restored = (scope ? readSecret(key) : Promise.resolve(null)).then(saved => completionFeed(Number(saved)))
    let stopped = false
    let busy = false
    let inspectTray = true
    let lastSaved: number | undefined
    let sdk: Awaited<ReturnType<typeof setupNotifications>> | undefined
    let pendingReceipt: Promise<void> | undefined
    const subs: { remove(): void }[] = []

    async function reconcileTray(feed: Awaited<typeof restored>) {
      const native = sdk
      if (!inspectTray || !native) return
      inspectTray = false
      try {
        const [tray, deviceId] = await Promise.all([native.getPresentedNotificationsAsync(), pushBinding(scope)])
        if (stopped) return
        const keys = new Set<string>()
        for (const notification of tray) {
          const { content, identifier } = notification.request
          const target = localCompletionTarget(content.data, scope) ?? boundCompletionTarget(content.data, deviceId)
          if (!target) {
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

    async function poll() {
      if (busy || stopped || AppState.currentState !== 'active') return
      busy = true
      try {
        const feed = await restored
        if (stopped) return
        // Remove stale OS entries without depending on gateway availability.
        await reconcileTray(feed)
        if (!scope) return
        let more: boolean
        do {
          if (stopped || AppState.currentState !== 'active') return
          const page = await api.completions(gateway, token, feed.after, 100)
          if (stopped || AppState.currentState !== 'active') return
          await reconcileTray(feed)
          const read = await loadRead()
          await pendingReceipt
          if (stopped || AppState.currentState !== 'active') return
          const batch = feed.consume(page, 100)
          more = batch.more
          const visible = visibleTurns.current?.scope === scope ? visibleTurns.current : null
          const display = batch.events.filter(item =>
            feed.claimPresentation(item) && shouldShowCompletion(item, visible, read.completionAt?.[scope]?.[item.session]))
          if (display.length) {
            // Completions are the page's own events here; a local banner is
            // the system notification, so the queue only handles fallback.
            const missed: Completion[] = []
            for (const item of display) {
              if (!system.current) { missed.push(item); continue }
              const shown = await showLocalCompletion(item, scope, preview.current ? item.title : undefined)
                .catch(() => false)
              if (!shown) missed.push(item)
            }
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
      void setupNotifications(async data => {
        // A local banner was already claimed by the poll that scheduled it.
        if (localCompletionTarget(data, scope)) return !stopped
        try {
          const [feed, deviceId] = await Promise.all([restored, pushBinding(scope)])
          const target = boundCompletionTarget(data, deviceId)
          return !stopped && !!target && feed.claimPresentation(target)
        } catch {
          return false
        }
      }).then(native => {
        if (stopped) return
        sdk = native
        function receive(response: NotificationResponse | null) {
          if (!response || response.actionIdentifier !== native.DEFAULT_ACTION_IDENTIFIER) return
          const { content, identifier } = response.notification.request
          native.clearLastNotificationResponse()
          if (!completionTarget(content.data) || lastTap.current === identifier) return
          lastTap.current = identifier
          void native.dismissNotificationAsync(identifier).catch(() => {})

          pendingReceipt = (async () => {
            const local = localCompletionTarget(content.data, scope)
            const deviceId = local ? undefined : await pushBinding(scope).catch(() => undefined)
            const target = local ?? boundCompletionTarget(content.data, deviceId)
            if (!target || (!local && !deviceId) || stopped || lastTap.current !== identifier) return
            const feed = await restored
            if (stopped || lastTap.current !== identifier) return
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
            if (stopped) return
            if (boundCompletionTarget(content.data, deviceId)) void poll()
            else void native.dismissNotificationAsync(identifier).catch(() => {})
          })
        }))
        if (supportsPush) subs.push(native.addPushTokenListener(setDeviceToken))
        receive(native.getLastNotificationResponse())
        void poll()
      }).catch(() => {
        if (!stopped) setStatus('此构建仅支持 App 内提醒')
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
  }, [gateway, token, scope, ready, changingConnection])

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
    if (!pending || consumedTap.current === pending.id || pending.scope !== scope ||
      changingConnection || !active || !ready || !navigation?.key) return
    let live = true
    const open = (bound: boolean) => {
      if (!live) return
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
  }, [pending, active, ready, navigation?.key, scope, changingConnection])

  useEffect(() => {
    if (!prefs || !token || !active || changingConnection) return
    let live = true
    let retry: ReturnType<typeof setTimeout>
    const sync = async () => {
      const ask = prompt.current
      prompt.current = false
      try {
        const next = await syncDevice(gateway, token, prefs, ask, () => live, deviceToken)
        if (live) {
          system.current = prefs.enabled && next.startsWith('系统通知已开启')
          setStatus(next)
        }
        await refreshDeviceNotice()
      } catch {
        if (live) {
          setStatus('设备设置待同步')
          void refreshDeviceNotice().catch(() => {})
          retry = setTimeout(sync, 30000)
        }
      }
    }
    void sync()
    return () => { live = false; clearTimeout(retry) }
  }, [gateway, token, prefs, active, deviceToken, changingConnection, refreshDeviceNotice])

  function change(next: NotificationPrefs) {
    prompt.current = next.enabled && !prefs?.enabled
    preview.current = next.preview
    setPrefs(next)
    void writeSecret(prefsKey, JSON.stringify(next)).catch(() => setStatus('无法保存通知偏好'))
  }

  return (
    <Settings.Provider value={{ prefs: prefs ?? defaults, status, change }}>
      {children}
      {banner && (
        <BannerOverlay>
          <View
            style={{
              position: 'absolute', top: insets.top + 4, left: 12, right: 12,
              flexDirection: 'row', alignItems: 'center', gap: 4,
              paddingLeft: 16, paddingRight: 6, paddingVertical: 5,
              backgroundColor: c.surface,
              borderWidth: 1, borderColor: c.border, borderRadius: 12, elevation: 5,
            }}
          >
            <Pressable
              accessibilityRole="button"
              accessibilityHint="查看本轮回复"
              onPress={() => { dismiss(); openTurn(banner, scope) }}
              style={{ flex: 1, paddingVertical: 6 }}
            >
              <Text numberOfLines={1} style={{ color: banner.status === 'failed' ? c.danger : c.text }}>
                {completionText(banner, prefs?.preview ? banner.title : undefined)}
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
          </View>
        </BannerOverlay>
      )}
    </Settings.Provider>
  )
}

export { supportsPush, supportsSystem }
