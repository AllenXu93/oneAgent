import { useCallback, useEffect, useRef, useState } from 'react'
import { AppState, Platform, type AppStateStatus } from 'react-native'

import type { Session, SessionList, TranscriptEvent, TranscriptView } from './api'
import { codec, refOf } from './api'
import { Subscriptions, type Checkpoint } from '../../../../shared/session-wire.ts'
import type { TurnResultUpdate } from './results'
export { applyTranscript } from './transcript'

// The gateway's push protocol. A connection asks for the session list and for
// the conversations it shows, then receives only what changed. Each transcript
// message carries the stored-event cursor it ends at, so a client that already
// has the history asks for the part after it instead of the whole page again.

export interface StreamUpdate {
  index: number
  event: TranscriptEvent
}

export interface StreamMessage {
  type: 'sessions' | 'transcript' | 'drafts' | 'turn_results' | 'workspaces_changed' | 'error'
  session?: string
  view?: TranscriptView
  status?: string
  events?: TranscriptEvent[]
  /** Replace the transcript with events instead of appending them. */
  reset?: boolean
  updates?: StreamUpdate[]
  results?: TurnResultUpdate[]
  checkpoint?: Checkpoint
  resumed_from?: number
  next_cursor?: number
  previous_cursor?: number
  has_earlier?: boolean
  upsert?: Session[]
  removed?: string[]
  total?: number
  all_sessions?: boolean
  /** A full list: replace the rows instead of patching them. */
  full?: boolean
  message?: string
  status_code?: number
}

export type StreamCommand =
  | { op: 'list'; limit?: number; all_sessions?: boolean }
  | {
      op: 'watch'
      session: string
      /** Omit for the default view, which includes the tool calls. */
      view?: Exclude<TranscriptView, 'default'>
      checkpoint?: boolean
      resume?: Checkpoint
      tail?: number
      /** Rebuild the server's window; used after a reload over HTTP. */
      reset?: boolean
      deltas?: boolean
      /** Keep the notification target's result live even after newer turns. */
      turn_id?: string
    }
  | { op: 'unwatch'; session: string }

// React Native accepts extra connection options as the constructor's third
// argument, which is where the Authorization header goes. The DOM typings that
// TypeScript resolves do not know that overload, so the constructor is cast.
interface SocketConstructor {
  new (
    uri: string,
    protocols?: string | string[] | null,
    options?: { headers?: Record<string, string> },
  ): WebSocket
}

export const Socket = WebSocket as unknown as SocketConstructor

/** streamUrl turns the gateway's http address into the WebSocket one. */
export function streamUrl(gateway: string): string {
  return gateway.replace(/\/+$/, '').replace(/^http/i, 'ws') + '/v1/stream'
}

/** applySessions replaces the rows a push names and drops the ones it removed. */
export function applySessions(current: Session[], msg: StreamMessage): Session[] {
  if (!msg.upsert?.length && !msg.removed?.length) return current
  const byKey = new Map(current.map((session) => [refOf(session), session]))
  for (const row of msg.upsert ?? []) byKey.set(refOf(row), row)
  for (const key of msg.removed ?? []) byKey.delete(key)
  return [...byKey.values()]
}

// A partial page cannot account for removals. Ask for a fresh snapshot
// when the membership changed, otherwise patch only rows with new activity.
export function reconcileRecent(current: SessionList, recent: SessionList): SessionList | undefined {
  if (recent.total !== current.total) return
  const latest = new Map(recent.sessions.map(row => [refOf(row), row]))
  const changed: Session[] = []
  for (const old of current.sessions) {
    const key = refOf(old)
    const row = latest.get(key)
    if (!row) continue
    latest.delete(key)
    if (row.updated_at !== old.updated_at || row.status !== old.status ||
        row.incomplete_reason !== old.incomplete_reason || row.state !== old.state) changed.push(row)
    if (!latest.size) break
  }
  if (latest.size) return
  return changed.length ? { ...current, sessions: applySessions(current.sessions, { type: 'sessions', upsert: changed }) } : current
}

interface StreamHandlers {
  onMessage: (message: StreamMessage) => void
  /** onOpen runs on every (re)connect; it should send the subscriptions. */
  onOpen?: (send: (command: StreamCommand) => void) => void
}

/**
 * useGatewayStream keeps one WebSocket to the gateway while enabled. A dropped
 * connection reconnects with a growing wait; onOpen sends the subscriptions
 * again, with the caller's current cursor. send is a no-op while the socket is
 * down, and the caller may keep a slow HTTP fallback then. A screen passes its
 * focus state as enabled, so a stack of visited screens holds one socket.
 */
export function useGatewayStream(
  gateway: string,
  token: string,
  enabled: boolean,
  handlers: StreamHandlers,
): { send: (command: StreamCommand) => void; connected: boolean } {
  const messageRef = useRef(handlers.onMessage)
  const openRef = useRef(handlers.onOpen)
  // Keep the latest callbacks without reconnecting when their identities
  // change; the socket effect depends only on the address and the token.
  useEffect(() => {
    messageRef.current = handlers.onMessage
    openRef.current = handlers.onOpen
  })

  const socketRef = useRef<WebSocket | null>(null)
  const sendRef = useRef<(command: StreamCommand) => void>(() => {})
  const [connected, setConnected] = useState(false)

  useEffect(() => {
    if (!gateway || !token || !enabled) return
    let stopped = false
    let timer: ReturnType<typeof setTimeout> | null = null
    let attempts = 0
    let legacy = false
    const browser = Platform.OS === 'web'
    // iOS suspends a backgrounded socket without closing it. Closing it here
    // makes the resume path explicit: the screen reconnects and asks for what
    // it missed instead of trusting a socket that may never speak again.
    let active = AppState.currentState === 'active'

    const connect = () => {
      if (stopped || !active) return
      if (socketRef.current && socketRef.current.readyState <= WebSocket.OPEN) return
      if (timer) {
        clearTimeout(timer)
        timer = null
      }
      let socket: WebSocket
      try {
        socket = browser
          ? new Socket(streamUrl(gateway) + '/browser', codec.protocols())
          : new Socket(streamUrl(gateway), legacy ? null : codec.protocols(), {
              headers: { Authorization: `Bearer ${token}` },
            })
        socket.binaryType = 'arraybuffer'
      } catch {
        schedule()
        return
      }
      const watches = new Subscriptions<TranscriptEvent>()
      let opened = false
      socketRef.current = socket
      const send = (command: StreamCommand) => {
        if (socket.readyState !== WebSocket.OPEN) return
        if (command.op === 'watch') watches.watch(command.session, command.view)
        if (command.op === 'unwatch') watches.unwatch(command.session)
        socket.send(JSON.stringify(command))
      }
      sendRef.current = send
      socket.onopen = () => {
        if (stopped || socketRef.current !== socket) return
        opened = true
        if (browser) socket.send(JSON.stringify({ token }))
        attempts = 0
        setConnected(true)
        openRef.current?.(send)
      }
      socket.onmessage = (event) => {
        if (stopped || socketRef.current !== socket) return
        if (socket.readyState !== WebSocket.OPEN) return
        try {
          const message = watches.receive(codec.message<StreamMessage>(event.data))
          if (message) messageRef.current(message)
        } catch {
          // Never append to a missing or corrupt base. Re-watch on a fresh connection.
          socket.close()
        }
      }
      socket.onclose = () => {
        if (stopped || socketRef.current !== socket) return
        // Some native stacks reject an old gateway's empty subprotocol.
        if (!opened && !browser && active) legacy = !legacy
        socketRef.current = null
        sendRef.current = () => {}
        setConnected(false)
        schedule()
      }
    }

    const schedule = () => {
      if (stopped || !active) return
      const wait = Math.min(15_000, 1_000 * 2 ** attempts)
      attempts = Math.min(attempts + 1, 4)
      timer = setTimeout(connect, wait)
    }

    const onAppState = (next: AppStateStatus) => {
      const nowActive = next === 'active'
      if (nowActive === active) return
      active = nowActive
      if (!active) {
        if (timer) {
          clearTimeout(timer)
          timer = null
        }
        const socket = socketRef.current
        socketRef.current = null
        sendRef.current = () => {}
        setConnected(false)
        socket?.close()
        return
      }
      // Back in front: reconnect at once, and let onOpen resubscribe from the
      // cursor this screen kept.
      attempts = 0
      connect()
    }
    const subscription = AppState.addEventListener('change', onAppState)

    connect()
    return () => {
      stopped = true
      subscription.remove()
      if (timer) clearTimeout(timer)
      socketRef.current?.close()
      socketRef.current = null
      sendRef.current = () => {}
      setConnected(false)
    }
  }, [gateway, token, enabled])

  const send = useCallback((command: StreamCommand) => sendRef.current(command), [])
  return { send, connected }
}
