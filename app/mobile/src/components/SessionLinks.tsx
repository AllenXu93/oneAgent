import { useCallback, useLayoutEffect, useMemo, useRef, type ReactNode } from 'react'
import { Alert } from 'react-native'
import { router, useFocusEffect } from 'expo-router'

import { api, ApiError, refOf, type Ref, type Session } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { useGatewayFeed } from '@/lib/gatewayStream'
import { SessionLinkContext, WatchTargets } from '@/lib/fileLinkContext'

export function SessionLinks({ origin: ref, children }: { origin: Ref; children: ReactNode }) {
  const { token, gateway, signOut, isCurrentConnection } = useAuth()
  const { list } = useGatewayFeed()
  const watchTargets = useMemo(() => {
    const targets = new Map<string, Session | null>()
    for (const row of list?.sessions ?? []) {
      if (row.machine !== ref.machine || !row.managed_id) continue
      targets.set(row.managed_id, targets.has(row.managed_id) ? null : row)
    }
    return targets
  }, [list, ref.machine])
  const sessions = useRef(watchTargets)
  useLayoutEffect(() => { sessions.current = watchTargets }, [watchTargets])
  const resolving = useRef<AbortController | null>(null)
  useFocusEffect(useCallback(() => () => {
    resolving.current?.abort()
    resolving.current = null
  }, []))
  const openSession = useCallback(async (target: string, watch = false) => {
    if (resolving.current || !isCurrentConnection()) return
    const request = new AbortController()
    resolving.current = request
    try {
      const row = (watch && sessions.current.get(target)) ||
        await api.resolveSession(gateway, token, ref, target, watch, request.signal)
      if (request.signal.aborted || !isCurrentConnection()) return
      if (refOf(row) === refOf(ref)) return Alert.alert('已在当前会话')
      router.push({ pathname: '/session', params: { machine: row.machine, engine: row.engine,
        native_id: row.native_id, title: row.custom_title || row.title || row.native_id } })
    } catch (error) {
      if (request.signal.aborted || !isCurrentConnection()) return
      if (error instanceof ApiError && error.status === 401) void signOut()
      else Alert.alert('无法打开会话', '请检查目标会话是否可用，以及网关是否已更新。')
    } finally {
      if (resolving.current === request) resolving.current = null
    }
  }, [gateway, token, ref, isCurrentConnection, signOut])
  return (
    <SessionLinkContext.Provider value={openSession}>
      <WatchTargets.Provider value={watchTargets}>{children}</WatchTargets.Provider>
    </SessionLinkContext.Provider>
  )
}
