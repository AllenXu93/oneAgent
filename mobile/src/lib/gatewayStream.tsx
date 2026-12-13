import {
  createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState,
  type ReactNode,
} from 'react'

import { api, ApiError, errorMessage, type SessionList, type WorkspaceGroup } from './api'
import { useAuth } from './auth'
import { activateCache, readCache, writeCache } from './cache'
import { notificationScope } from './completionDevice'
import { activateResultFiles } from './resultFiles'
import { applySessions, useGatewayStream, type StreamCommand, type StreamMessage } from './stream'

type Sender = (command: StreamCommand) => void
type Watch = { key: string; onOpen: (send: Sender) => void; onMessage: (message: StreamMessage) => void }
type Scoped<T> = { scope: string; value: T }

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
  const { gateway, token, ready, changingConnection, signOut } = useAuth()
  const scope = useMemo(() => ready && token && !changingConnection ? notificationScope(gateway, token) : '',
    [ready, gateway, token, changingConnection])
  const currentScope = useRef(scope)
  const sequence = useRef(0)
  const [streamAll, setStreamAll] = useState(false)
  const active = useRef<Watch | null>(null)
  const listRef = useRef<Scoped<SessionList> | null>(null)
  const [snapshot, setSnapshot] = useState<Scoped<SessionList> | null>(null)
  const [groups, setGroups] = useState<Scoped<WorkspaceGroup[]> | null>(null)
  const [failure, setFailure] = useState<Scoped<string> | null>(null)

  useLayoutEffect(() => {
    currentScope.current = scope
    sequence.current++
    activateCache(scope)
    activateResultFiles(scope)
  }, [scope])

  const receiveList = useCallback((owner: string, value: SessionList, persist: boolean) => {
    if (owner !== currentScope.current) return
    const next = { scope: owner, value }
    listRef.current = next
    setSnapshot(next)
    if (persist) {
      // The full index may exceed the on-disk cache budget. Keep a recent
      // window for startup and replace it with the complete live index.
      const recent = value.sessions.map(row => ({ row, updated: Date.parse(row.updated_at) || 0 }))
        .sort((a, b) => b.updated - a.updated)
        .slice(0, 200).map(({ row }) => row)
      writeCache(owner, 'sessions', { sessions: recent, total: value.total })
    }
  }, [])

  const refreshGroups = useCallback(async () => {
    if (!scope) return
    try {
      const value = await api.workspaces(gateway, token)
      if (scope !== currentScope.current) return
      setGroups({ scope, value })
      writeCache(scope, 'workspaces', value)
    } catch {
      // Keep the existing workspace map if the gateway is unavailable.
    }
  }, [scope, gateway, token])

  const refresh = useCallback(async () => {
    if (!scope) return
    const mine = ++sequence.current
    void refreshGroups()
    try {
      const value = await api.list(gateway, token, 0)
      if (mine !== sequence.current || scope !== currentScope.current) return
      receiveList(scope, value, true)
      setFailure(null)
    } catch (error) {
      if (mine !== sequence.current || scope !== currentScope.current) return
      setFailure({ scope, value: errorMessage(error) })
      if (error instanceof ApiError && (error.status === 401 || error.status === 403)) void signOut()
    }
  }, [scope, gateway, token, receiveList, refreshGroups, signOut])

  const { connected, send } = useGatewayStream(gateway, token, !!scope, {
    onOpen: (write) => {
      if (!scope) return
      setStreamAll(false)
      write({ op: 'list', all_sessions: true })
      void refreshGroups()
      active.current?.onOpen(write)
    },
    onMessage: (message) => {
      if (!scope || scope !== currentScope.current) return
      if (message.type === 'sessions') {
        // An older gateway caps the stream. Let HTTP keep the complete set.
        if (!message.all_sessions) return
        setStreamAll(true)
        sequence.current++
        const previous = listRef.current?.scope === scope ? listRef.current.value : null
        const sessions = message.full ? message.upsert ?? [] : applySessions(previous?.sessions ?? [], message)
        receiveList(scope, { sessions, total: sessions.length }, true)
        setFailure(null)
      } else if (message.type === 'workspaces_changed') {
        void refreshGroups()
      } else if (message.session && message.session === active.current?.key) {
        active.current.onMessage(message)
      } else if (message.type === 'error' && !message.session) {
        setFailure({ scope, value: message.message || '同步失败' })
      }
    },
  })

  useEffect(() => {
    if (!scope) return
    let alive = true
    void readCache<SessionList>(scope, 'sessions').then(cached => {
      if (alive && cached && listRef.current?.scope !== scope) receiveList(scope, cached, false)
    })
    void readCache<WorkspaceGroup[]>(scope, 'workspaces').then(cached => {
      if (alive && cached) setGroups(current => current?.scope === scope ? current : { scope, value: cached })
    })
    void Promise.resolve().then(() => { if (alive) void refresh() })
    return () => { alive = false }
  }, [scope, receiveList, refresh])

  useEffect(() => {
    if (!scope || (connected && streamAll)) return
    const timer = setInterval(() => void refresh(), connected ? 60_000 : 15_000)
    return () => clearInterval(timer)
  }, [scope, connected, streamAll, refresh])

  const subscribe = useCallback((watch: Watch) => {
    const previous = active.current
    if (previous && previous.key !== watch.key) send({ op: 'unwatch', session: previous.key })
    active.current = watch
    watch.onOpen(send)
    return () => {
      if (active.current !== watch) return
      active.current = null
      send({ op: 'unwatch', session: watch.key })
    }
  }, [send])

  const sendFor = useCallback((key: string, command: StreamCommand) => {
    if (active.current?.key === key) send(command)
  }, [send])

  return (
    <FeedContext.Provider value={{
      scope, list: snapshot?.scope === scope ? snapshot.value : null,
      groups: groups?.scope === scope ? groups.value : [],
      error: failure?.scope === scope ? failure.value : '',
      connected, refresh, subscribe, sendFor,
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
  const { connected, scope, subscribe, sendFor } = useGatewayFeed()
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
  return { connected, send }
}
