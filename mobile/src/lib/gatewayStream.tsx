import {
  createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState,
  type ReactNode,
} from 'react'

import { api, ApiError, errorMessage, refOf, type SessionList, type WorkspaceGroup } from './api'
import { useAuth } from './auth'
import { activateCache, readCache, writeCache } from './cache'
import { notificationScope } from './completionDevice'
import { useAppForeground, useSingleFlight } from './polling'
import { activateResultFiles } from './resultFiles'
import { applySessions, reconcileRecent, useGatewayStream, type StreamCommand, type StreamMessage } from './stream'

type Sender = (command: StreamCommand) => void
type Watch = { key: string; onOpen: (send: Sender) => void; onMessage: (message: StreamMessage) => void }
type FeedOwner = { scope: string; isCurrentConnection: () => boolean }
type Scoped<T> = { owner: FeedOwner; value: T }

interface GatewayFeed {
  scope: string
  list: SessionList | null
  groups: WorkspaceGroup[]
  error: string
  connected: boolean
  refresh: () => Promise<void>
  subscribe: (watch: Watch) => () => void
  sendFor: (key: string, command: StreamCommand) => void
}

const FeedContext = createContext<GatewayFeed | null>(null)

export function GatewayStreamProvider({ children }: { children: ReactNode }) {
  const { gateway, token, ready, changingConnection, isCurrentConnection, signOut } = useAuth()
  const scope = useMemo(() => ready && token && !changingConnection ? notificationScope(gateway, token) : '',
    [ready, gateway, token, changingConnection])
  // Storage keys can repeat after A → B → A; in-memory rows belong to one login.
  const owner = useMemo(() => ({ scope, isCurrentConnection }), [scope, isCurrentConnection])
  const currentOwner = useRef<FeedOwner>(owner)
  const foreground = useAppForeground()
  const sequence = useRef(0)
  const workspaceRevision = useRef(0)
  const [streamAll, setStreamAll] = useState(false)
  const active = useRef<Scoped<Watch> | null>(null)
  const listRef = useRef<Scoped<SessionList> | null>(null)
  const [snapshot, setSnapshot] = useState<Scoped<SessionList> | null>(null)
  const [groups, setGroups] = useState<Scoped<WorkspaceGroup[]> | null>(null)
  const [failure, setFailure] = useState<Scoped<string> | null>(null)
  const pendingCache = useRef<Scoped<SessionList> | null>(null)
  const cacheTimer = useRef<ReturnType<typeof setTimeout> | null>(null)

  useLayoutEffect(() => {
    currentOwner.current = owner
    sequence.current++
    activateCache(scope)
    activateResultFiles(scope)
    return () => {
      if (cacheTimer.current) clearTimeout(cacheTimer.current)
      cacheTimer.current = null
      pendingCache.current = null
    }
  }, [owner, scope])

  const flushListCache = useCallback(() => {
    if (cacheTimer.current) clearTimeout(cacheTimer.current)
    cacheTimer.current = null
    const pending = pendingCache.current
    pendingCache.current = null
    if (!pending || pending.owner !== currentOwner.current || !pending.owner.isCurrentConnection()) return
    // The full index may exceed the cache budget; keep its recent window.
    const recent = pending.value.sessions.map(row => ({ row, updated: Date.parse(row.updated_at) || 0 }))
      .sort((a, b) => b.updated - a.updated)
      .slice(0, 200).map(({ row }) => row)
    writeCache(pending.owner.scope, 'sessions', { sessions: recent, total: pending.value.total })
  }, [])

  const receiveList = useCallback((owner: FeedOwner, value: SessionList, persist: boolean) => {
    if (owner !== currentOwner.current) return
    const next = { owner, value }
    listRef.current = next
    setSnapshot(next)
    if (persist) {
      pendingCache.current = next
      cacheTimer.current ??= setTimeout(flushListCache, 1000)
    }
  }, [flushListCache])

  useEffect(() => {
    if (!foreground) flushListCache()
  }, [foreground, flushListCache])

  const refreshGroups = useSingleFlight(owner, !!scope && foreground, async (signal) => {
    try {
      for (;;) {
        const revision = workspaceRevision.current
        const value = await api.workspaces(gateway, token, signal)
        if (signal.aborted || owner !== currentOwner.current || !isCurrentConnection()) return
        if (revision !== workspaceRevision.current) continue
        setGroups({ owner, value })
        writeCache(scope, 'workspaces', value)
        return
      }
    } catch {
      // Keep the existing workspace map if the gateway is unavailable.
    }
  })

  const refresh = useSingleFlight(owner, !!scope && foreground, async (signal) => {
    const mine = sequence.current
    void refreshGroups()
    try {
      const value = await api.list(gateway, token, 0, signal)
      if (signal.aborted || mine !== sequence.current || owner !== currentOwner.current || !isCurrentConnection()) return
      sequence.current++
      receiveList(owner, value, true)
      setFailure(null)
    } catch (error) {
      if (signal.aborted || mine !== sequence.current || owner !== currentOwner.current || !isCurrentConnection()) return
      setFailure({ owner, value: errorMessage(error) })
      if (error instanceof ApiError && (error.status === 401 || error.status === 403)) void signOut()
    }
  })

  const { connected, send } = useGatewayStream(gateway, token, !!scope, {
    onOpen: (write) => {
      if (!scope || !isCurrentConnection()) return
      setStreamAll(false)
      write({ op: 'list', all_sessions: true })
      void refreshGroups()
      if (active.current?.owner === owner) active.current.value.onOpen(write)
    },
    onMessage: (message) => {
      if (!scope || owner !== currentOwner.current || !isCurrentConnection()) return
      if (message.type === 'sessions') {
        // An older gateway caps the stream. Let HTTP keep the complete set.
        if (!message.all_sessions) return
        setStreamAll(true)
        sequence.current++
        const previous = listRef.current?.owner === owner ? listRef.current.value : null
        const sessions = message.full ? message.upsert ?? [] : applySessions(previous?.sessions ?? [], message)
        receiveList(owner, { sessions, total: sessions.length }, true)
        setFailure(null)
      } else if (message.type === 'workspaces_changed') {
        workspaceRevision.current++
        void refreshGroups()
      } else if (active.current?.owner === owner && message.session === active.current.value.key) {
        active.current.value.onMessage(message)
      } else if (message.type === 'error' && !message.session) {
        setFailure({ owner, value: message.message || '同步失败' })
      }
    },
  })

  useEffect(() => {
    if (!scope) return
    let alive = true
    void readCache<SessionList>(scope, 'sessions').then(cached => {
      if (alive && cached && isCurrentConnection() && listRef.current?.owner !== owner) receiveList(owner, cached, false)
    })
    void readCache<WorkspaceGroup[]>(scope, 'workspaces').then(cached => {
      if (alive && cached && owner === currentOwner.current && isCurrentConnection()) {
        setGroups(current => current?.owner === owner ? current : { owner, value: cached })
      }
    })
    return () => { alive = false }
  }, [owner, scope, receiveList, isCurrentConnection])

  useEffect(() => {
    if (scope && foreground) void refresh()
  }, [scope, foreground, refresh])

  // A socket can stay open after losing a list update. Check only recent
  // activity while connected, and never let a slow probe undo a later push.
  const liveList = connected && streamAll
  const verifyRecent = useSingleFlight(owner, !!scope && foreground && liveList, async signal => {
    const mine = sequence.current
    try {
      const recent = await api.list(gateway, token, 20, signal)
      if (signal.aborted || mine !== sequence.current || listRef.current?.owner !== owner || !isCurrentConnection()) return
      const current = listRef.current.value
      const next = reconcileRecent(current, recent)
      if (next === current) return
      if (!next) return refresh()
      sequence.current++
      receiveList(owner, next, true)
    } catch (error) {
      if (!signal.aborted && isCurrentConnection() && error instanceof ApiError &&
          (error.status === 401 || error.status === 403)) void signOut()
    }
  })

  useEffect(() => {
    if (!scope || !foreground) return
    const tick = liveList ? verifyRecent : refresh
    const timer = setInterval(() => void tick(), connected && !liveList ? 60_000 : 15_000)
    return () => clearInterval(timer)
  }, [scope, foreground, connected, liveList, refresh, verifyRecent])

  const subscribe = useCallback((watch: Watch) => {
    const previous = active.current
    if (previous?.owner === owner && previous.value.key !== watch.key) send({ op: 'unwatch', session: previous.value.key })
    const enrollment = { owner, value: watch }
    active.current = enrollment
    watch.onOpen(send)
    return () => {
      if (active.current !== enrollment) return
      active.current = null
      if (currentOwner.current === owner) send({ op: 'unwatch', session: watch.key })
    }
  }, [owner, send])

  const sendFor = useCallback((key: string, command: StreamCommand) => {
    const watch = active.current
    if (watch?.owner === currentOwner.current && watch.value.key === key && watch.owner.isCurrentConnection()) send(command)
  }, [send])

  return (
    <FeedContext.Provider value={{
      scope, list: snapshot?.owner === owner ? snapshot.value : null,
      groups: groups?.owner === owner ? groups.value : [],
      error: failure?.owner === owner ? failure.value : '',
      connected: !!scope && connected, refresh, subscribe, sendFor,
    }}>
      {children}
    </FeedContext.Provider>
  )
}

export function useGatewayFeed() {
  const feed = useContext(FeedContext)
  if (!feed) throw new Error('GatewayStreamProvider is missing')
  return feed
}

export function useConversationStream(key: string, enabled: boolean, handlers: Omit<Watch, 'key'>) {
  const { connected, scope, list, subscribe, sendFor } = useGatewayFeed()
  const row = useMemo(() => enabled ? list?.sessions.find(row => refOf(row) === key) : undefined,
    [list, key, enabled])
  const latest = useRef(handlers)
  useLayoutEffect(() => { latest.current = handlers })
  useEffect(() => {
    if (!scope || !enabled) return
    return subscribe({
      key,
      onOpen: write => latest.current.onOpen(write),
      onMessage: message => latest.current.onMessage(message),
    })
  }, [scope, key, enabled, subscribe])
  const send = useCallback((command: StreamCommand) => sendFor(key, command), [key, sendFor])
  return { connected, send, row }
}
