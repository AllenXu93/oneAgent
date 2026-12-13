import { useCallback, useEffect, useRef, useState } from 'react'
import { AppState, type AppStateStatus } from 'react-native'

import type { Session, Transcript, TranscriptEvent, TranscriptView } from './api'
import { refOf } from './api'
import type { TurnResultUpdate } from './results'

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
  next_cursor?: number
  previous_cursor?: number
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
      after?: number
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

/**
 * applyTranscript folds one push into the transcript on screen. A reset means
 * the server replaced its window (a first load, a view switch, or a reparse).
 * Otherwise updates fill entries already shown and events are appended. A page
 * whose first event predates the last one we have is a replay under an old
 * cursor, so it replaces the history rather than duplicating it.
 */
export function applyTranscript(current: Transcript | null, msg: StreamMessage): Transcript | null {
  const events = msg.events ?? []
  const updates = msg.updates ?? []
  // A message with no entries can still move the cursor, such as when every
  // new event was filtered out of the chat view. Keep it for the next resume.
  const changed =
    msg.reset ||
    updates.length > 0 ||
    events.length > 0 ||
    msg.status !== undefined ||
    msg.next_cursor !== undefined
  if (!changed) return current
  if (msg.reset || !current) {
    return {
      session: msg.session ?? current?.session ?? '',
      status: msg.status ?? current?.status ?? '',
      events,
      next_cursor: msg.next_cursor ?? 0,
      previous_cursor: msg.previous_cursor ?? 0,
    }
  }
  const merged = [...current.events]
  for (const update of updates) {
    const id = update.event.message_id
    const index = id && merged[update.index]?.message_id !== id
      ? merged.findIndex(event => event.message_id === id)
      : update.index
    if (index >= 0 && index < merged.length) merged[index] = update.event
  }
  if (events.length) {
    const last = merged[merged.length - 1]
    if (last && Date.parse(events[0].ts) < Date.parse(last.ts)) {
      merged.splice(0, merged.length, ...events)
    } else {
      merged.push(...events)
    }
  }
  return {
    ...current,
    status: msg.status ?? current.status,
    events: merged,
    next_cursor: msg.next_cursor ?? current.next_cursor,
  }
}

/** applySessions replaces the rows a push names and drops the ones it removed. */
export function applySessions(current: Session[], msg: StreamMessage): Session[] {
  if (!msg.upsert?.length && !msg.removed?.length) return current
  const byKey = new Map(current.map((session) => [refOf(session), session]))
  for (const row of msg.upsert ?? []) byKey.set(refOf(row), row)
  for (const key of msg.removed ?? []) byKey.delete(key)
  return [...byKey.values()]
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
        socket = new Socket(streamUrl(gateway), null, {
          headers: { Authorization: `Bearer ${token}` },
        })
      } catch {
        schedule()
        return
      }
      socketRef.current = socket
      const send = (command: StreamCommand) => {
        if (socket.readyState === WebSocket.OPEN) socket.send(JSON.stringify(command))
      }
      sendRef.current = send
      socket.onopen = () => {
        if (stopped || socketRef.current !== socket) return
        attempts = 0
        setConnected(true)
        openRef.current?.(send)
      }
      socket.onmessage = (event) => {
        if (stopped || socketRef.current !== socket) return
        if (typeof event.data !== 'string') return
        try {
          messageRef.current(JSON.parse(event.data) as StreamMessage)
        } catch {
          // A frame that is not our JSON is not a reason to drop the stream.
        }
      }
      socket.onclose = () => {
        if (socketRef.current === socket) {
          socketRef.current = null
          sendRef.current = () => {}
          setConnected(false)
        }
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
        socketRef.current?.close()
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
