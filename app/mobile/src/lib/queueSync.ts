import { useEffect, useState, type Dispatch, type RefObject, type SetStateAction } from 'react'

import { api, ApiError, refOf, type Ref, type Transcript } from './api'
import { queuedDrafts, queuedKey } from './composerDrafts'
import { reconcileQueue, type Queued } from './echoes'

type Queue = { session: string; items: Queued[] }

// Queue commands read the owning daemon. Don't poll idle sessions indefinitely,
// and invalidate any earlier read when a local mutation begins.
export function useQueueSync(
  gateway: string, token: string, ref: Ref, managedID: string | undefined,
  active: boolean, connected: boolean, running: boolean, busy: boolean,
  transcript: RefObject<Transcript | null>, setQueue: Dispatch<SetStateAction<Queue>>,
  signOut: () => Promise<void>, connection: () => boolean, detailsOpen: boolean,
) {
  const [snapshot, setSnapshot] = useState<{ ref: Ref; managedID?: string; approval?: string; approvalOptions?: string[]; activeTurn?: string }>()
  const [error, setError] = useState('')
  useEffect(() => {
    if (!active || !managedID || busy) return
    const controller = new AbortController()
    let timer: ReturnType<typeof setTimeout> | undefined
    async function refresh() {
      let repeat = running
      try {
        const { result, approval, approvalOptions, activeTurn } = await api.queue(gateway, token, ref, controller.signal)
        if (controller.signal.aborted) return
        setSnapshot({ ref, managedID, approval, approvalOptions, activeTurn })
        repeat ||= result.length > 0 || !!activeTurn
        const events = transcript.current?.events ?? []
        setQueue(previous => reconcileQueue(previous, refOf(ref), result, events,
          turn => queuedDrafts.read(connection, queuedKey(refOf(ref), turn))))
        setError('')
      } catch (caught) {
        if (controller.signal.aborted) return
        setSnapshot(undefined)
        if (caught instanceof ApiError && caught.status === 401) {
          void signOut()
          return
        }
        if (caught instanceof ApiError && caught.status === 403) {
          setQueue({ session: refOf(ref), items: [] })
          setError('当前令牌没有队列管理权限')
          return
        }
        setError('排队状态未同步，请稍后重试')
        repeat = true
      }
      if (repeat) timer = setTimeout(() => void refresh(), 30_000)
    }
    void refresh()
    return () => {
      controller.abort()
      clearTimeout(timer)
    }
  }, [active, busy, connected, connection, detailsOpen, gateway, managedID, ref, running, setQueue, signOut, token, transcript])
  const current = managedID && snapshot?.ref === ref && snapshot.managedID === managedID ? snapshot : undefined
  return { error: managedID ? error : '', approval: current?.approval, approvalOptions: current?.approvalOptions,
    activeTurn: current?.activeTurn, clearSnapshot: () => setSnapshot(undefined) }
}
