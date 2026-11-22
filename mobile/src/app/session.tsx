import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ActivityIndicator,
  AppState,
  Alert,
  FlatList,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from 'react-native'
import { Redirect, router, useFocusEffect, useLocalSearchParams } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { Archive, ArrowDown, ChevronLeft, CircleSlash, Ellipsis, RefreshCw, Square, Terminal } from 'lucide-react-native'

import { CompletionTurn } from '@/components/CompletionTurn'
import { RemoteTerminal } from '@/components/RemoteTerminal'
import { AgentActions } from '@/components/AgentActions'
import { completionKey, completionOnly, completionTarget, visibleTurns } from '@/lib/completions'
import { Composer } from '@/components/Composer'
import { ResultMediaContext, type PictureTarget } from '@/components/ResultMedia'
import { OriginalImageModal } from '@/components/TurnResults'
import { Segmented } from '@/components/Segmented'
import { SessionAgents } from '@/components/SessionAgents'
import { EchoRow, TurnRow, UsageFooter } from '@/components/TurnView'
import { MenuRow, Sheet, SheetSection } from '@/components/Sheet'
import { StatusDot, toneColor } from '@/components/StatusDot'
import {
  ApiError,
  api,
  errorMessage,
  refOf,
  type MachineInfo,
  type ModelInfo,
  type Ref,
  type Session,
  type Transcript,
  type TranscriptEvent,
  type TranscriptView,
} from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { deleteCache, historyKey, readCache, saveConversation, writeCache, type CachedConversation } from '@/lib/cache'
import { notificationScope } from '@/lib/completionDevice'
import {
  clock,
  effortLabel,
  isLive,
  shortPath,
  statusLabel,
  statusTone,
  title,
} from '@/lib/format'
import { applyTranscript } from '@/lib/stream'
import { useConversationStream } from '@/lib/gatewayStream'
import { imageSend, uploadImages, type DraftImage, type ImageSend } from '@/lib/imageDrafts'
import { mergeResults, purgeResults, saveResult } from '@/lib/resultCache'
import { matchesImagePrompt, type TurnResult } from '@/lib/results'
import { useTheme } from '@/lib/theme'
import { buildTurns, type Turn } from '@/lib/turns'
import { markRead } from '@/lib/unread'

// Echo is a message typed here that the transcript has not caught up with. It
// is drawn as the user's own bubble with a sending mark until the real event
// arrives, so a send never looks lost while a machine resumes or uploads.
interface Echo {
  id: number
  requestID: string
  text: string
  at: string
  images: DraftImage[]
  /** The send receipt binds a draft to the CLI's formal user event. */
  accepted?: boolean
  unknown?: boolean
  turnID?: string
  // The newest event the transcript had when this message was sent. A real
  // event at or after it is the one this echo was waiting for, so matching
  // stays off the phone's clock, which may differ from the machine's.
  after: string
}

// maxWindow matches the gateway's streamMaxTail: one watch asks for at most
// this many stored events.
const maxWindow = 4000

// Queued is a message waiting behind the running turn. The turn ID is what
// steer and remove act on.
interface Queued {
  turnID: string
  text: string
  steerable: boolean
  images: DraftImage[]
}

function throughOf(events: TranscriptEvent[], fallback?: string): string {
  let at = Date.parse(fallback ?? '')
  // Without a fallback the first event must still be able to win.
  if (!Number.isFinite(at)) at = 0
  for (const event of events) {
    const ts = Date.parse(event.ts)
    if (Number.isFinite(ts) && ts > at) at = ts
  }
  return Number.isFinite(at) && at > 0 ? new Date(at).toISOString() : ''
}

// settleEchoes matches formal events at or after the previous transcript tip.
// The receipt narrows matching to the accepted turn and exactly one user message.
function settleEchoes(
  state: { session: string; items: Echo[] },
  session: string,
  events: TranscriptEvent[],
): { session: string; items: Echo[] } {
  if (state.session !== session) return { session, items: [] }
  if (!state.items.length || !events.length) return state
  const used = new Set<number>()
  const kept = state.items.filter((echo) => {
    if (!echo.accepted || !echo.turnID) return true
    const from = Date.parse(echo.after)
    const matches: number[] = []
    events.forEach((event, i) => {
      if (used.has(i) || event.type !== 'user' || event.turn_id !== echo.turnID) return
      if (Number.isFinite(from) && Date.parse(event.ts) < from) return
      if (echo.images.length ? matchesImagePrompt(event.parts, echo.text, echo.images.length) : event.text === echo.text) {
        matches.push(i)
      }
    })
    if (matches.length !== 1) return true
    used.add(matches[0])
    return false
  })
  return kept.length === state.items.length ? state : { session, items: kept }
}

// dropStarted removes queued rows whose turn is already in the transcript.
function dropStarted(
  state: { session: string; items: Queued[] },
  session: string,
  events: TranscriptEvent[],
): { session: string; items: Queued[] } {
  if (state.session !== session || !state.items.length) return state
  const started = new Set(events.map((event) => event.turn_id).filter(Boolean))
  const kept = state.items.filter((item) => !started.has(item.turnID))
  return kept.length === state.items.length ? state : { session, items: kept }
}

export default function SessionScreen() {
  const params = useLocalSearchParams<{
    machine: string; engine: string; native_id: string; turn_id?: string; status?: string; notification_scope?: string
  }>()
  const { gateway, token, changingConnection } = useAuth()
  const scope = useMemo(() => token ? notificationScope(gateway, token) : '', [gateway, token])
  if (changingConnection) return <Redirect href="/" />
  if (!params.turn_id) return <ConversationScreen key={JSON.stringify([scope, refOf(params)])} scope={scope} />
  if (!token) return <Redirect href="/settings" />
  if (changingConnection || params.notification_scope !== scope) return <Redirect href="/" />
  if (![params.machine, params.engine, params.native_id].every(part => typeof part === 'string' && part)) return <Redirect href="/" />
  const target = completionTarget({ session: refOf(params), turn_id: params.turn_id, status: params.status })
  if (!target) return <Redirect href="/" />
  return <CompletionTurn key={JSON.stringify([scope, completionKey(target)])} target={target} gateway={gateway} token={token} scope={scope} />
}

function ConversationScreen({ scope }: { scope: string }) {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { token, gateway, signOut } = useAuth()
  const params = useLocalSearchParams<{
    machine?: string
    engine?: string
    native_id?: string
    title?: string
  }>()

  const ref = useMemo<Ref>(
    () => ({
      machine: params.machine ?? '',
      engine: params.engine ?? '',
      native_id: params.native_id ?? '',
    }),
    [params.machine, params.engine, params.native_id],
  )
  const valid = ref.machine !== '' && ref.engine !== '' && ref.native_id !== ''

  const [session, setSession] = useState<Session | null>(null)
  const [terminalOpen, setTerminalOpen] = useState(false)
  const closeTerminal = useCallback(() => setTerminalOpen(false), [])

  const [transcript, setTranscript] = useState<Transcript | null>(null)
  const [drafts, setDrafts] = useState<TranscriptEvent[]>([])
  const [turnResults, setTurnResults] = useState(() => new Map<string, TurnResult>())
  const [authorizedResults, setAuthorizedResults] = useState(true)
  const [originalImage, setOriginalImage] = useState<PictureTarget>()
  // The default view keeps the tool calls, so the work is visible while it
  // happens; 工具 adds their input, output and the thinking between them.
  const [view, setView] = useState<TranscriptView>('default')
  const [hydratedView, setHydratedView] = useState<TranscriptView | null>(null)
  const [echoes, setEchoes] = useState<{ session: string; items: Echo[] }>({
    session: '',
    items: [],
  })
  const [queued, setQueued] = useState<{ session: string; items: Queued[] }>({
    session: '',
    items: [],
  })
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  // The socket is the live path. After a moment without it the status line
  // would look frozen, so the screen names the reconnection.
  const [reconnecting, setReconnecting] = useState(false)
  const [error, setError] = useState('')
  const [sendError, setSendError] = useState('')
  const [notice, setNotice] = useState('')
  const [sending, setSending] = useState(false)
  const [menuOpen, setMenuOpen] = useState(false)
  // The session whose history the user scrolled away from. Keying it by the
  // session means a route change hides the button without an effect writing
  // state during the render that opened the new conversation.
  const [jumpAt, setJumpAt] = useState<string | null>(null)
  const [machineInfo, setMachineInfo] = useState<MachineInfo | null>(null)
  const [sessionModel, setSessionModel] = useState('')
  const [sessionEffort, setSessionEffort] = useState('')
  // A pick is a change for the next message, not the session's setting; it
  // clears once the message carries it. Keying it by session keeps one
  // conversation's pick from reaching another.
  const [modelPick, setModelPick] = useState<{ session: string; value: string }>({ session: '', value: '' })
  const [effortPick, setEffortPick] = useState<{ session: string; value: string }>({
    session: '',
    value: '',
  })
  const [picker, setPicker] = useState<'model' | 'effort' | null>(null)

  const seq = useRef(0)
  const nextEcho = useRef(1)
  const imageAttempt = useRef<ImageSend | null>(null)
  const sendingNow = useRef(false)
  const listRef = useRef<FlatList<Turn>>(null)
  // The transcript window grows as the user reads back. The watch takes a tail
  // size, so an older page is the same subscription with a bigger window.
  const windowSize = useRef(200)
  const historyEnd = useRef(false)
  const loadingOlder = useRef(false)
  const historyBefore = useRef<{ ts?: string; count: number } | null>(null)
  const olderSeq = useRef(0)
  // The conversation opens at its newest message. Until the user drags the
  // list, every layout pass follows the end; after a drag, only a list already
  // at the bottom keeps following. Measuring distance before that would let
  // the first layout pass claim the user had scrolled away.
  const atBottom = useRef(true)
  const userMoved = useRef(false)
  // switched says the last message asked for another model or effort, so the
  // row the gateway answers with may not have it yet.
  const switched = useRef(false)

  const sessionKey = refOf(ref)
  const showJump = jumpAt === sessionKey
  const modelChoice = modelPick.session === sessionKey ? modelPick.value : ''
  const effortChoice = effortPick.session === sessionKey ? effortPick.value : ''
  // What a reconnect resumes from, and the view the socket is subscribed to.
  const cursor = useRef(0)
  const currentView = useRef<TranscriptView>(view)
  const streamConnected = useRef(false)
  // The latest transcript and row, for the socket handler: a push may land
  // between renders, and the echo/read decisions need the merged result.
  const transcriptRef = useRef<Transcript | null>(null)
  const sessionRef = useRef<Session | null>(null)
  useEffect(() => {
    let active = true
    currentView.current = view
    seq.current++
    olderSeq.current++
    cursor.current = 0
    historyEnd.current = false
    loadingOlder.current = false
    void readCache<CachedConversation>(scope, 'history', historyKey(sessionKey, view)).then(cached => {
      if (!active) return
      setDrafts([])
      transcriptRef.current = cached?.transcript ?? null
      cursor.current = cached?.transcript.next_cursor ?? 0
      setTranscript(cached?.transcript ?? null)
      if (cached?.row && !sessionRef.current) {
        sessionRef.current = cached.row
        setSession(cached.row)
        setSessionModel(cached.row.model ?? '')
        setSessionEffort(cached.row.effort ?? '')
      }
      if (cached) setLoading(false)
      setHydratedView(view)
    })
    return () => { active = false }
  }, [scope, sessionKey, view])

  const dropCachedHistory = useCallback(() => {
    for (const choice of ['default', 'chat', 'full'] as const) {
      deleteCache(scope, 'history', historyKey(sessionKey, choice))
    }
    transcriptRef.current = null
    purgeResults(scope, sessionKey)
    setAuthorizedResults(false)
    setOriginalImage(undefined)
    setTurnResults(new Map())
    setTranscript(null)
    setLoading(false)
  }, [scope, sessionKey])

  // Only the session in front holds a socket. Leaving it closes the watch, so
  // a stack of visited sessions does not keep waking up.
  const viewport = useRef({ scope, session: sessionKey, turns: new Set<string>() })
  const onVisible = useCallback(({ viewableItems }: { viewableItems: { item: Turn }[] }) => {
    viewport.current.turns = new Set(viewableItems.flatMap(({ item }) => item.key.startsWith('id:') ? [item.key.slice(3)] : []))
  }, [])
  const [focused, setFocused] = useState(false)
  useFocusEffect(
    useCallback(() => {
      setFocused(true)
      const visible = viewport.current
      visibleTurns.current = visible
      return () => {
        if (visibleTurns.current === visible) visibleTurns.current = null
        setFocused(false)
      }
    }, []),
  )

  // Watch the focused conversation on the app's existing gateway connection.
  const { send: streamSend, connected } = useConversationStream(sessionKey, focused && valid && hydratedView === view, {
    onMessage: (message) => {
      if (message.session !== sessionKey || hydratedView !== view || (message.view && message.view !== view)) return
      if (message.type === 'turn_results' && message.results?.length) {
        const updates = message.results
        for (const update of updates) saveResult(scope, sessionKey, update.turn_id, update.result)
        setTurnResults(current => mergeResults(current, updates))
        return
      }
      if (message.type === 'drafts') {
        setDrafts(message.events ?? [])
        return
      }
      if (message.type === 'transcript') {
        if (message.reset) setDrafts([])
        seq.current++
        const next = applyTranscript(transcriptRef.current, message)
        if (next && next !== transcriptRef.current) {
          setAuthorizedResults(true)
          transcriptRef.current = next
          cursor.current = next.next_cursor ?? 0
          setTranscript(next)
          saveConversation(scope, sessionKey, view, { row: sessionRef.current ?? undefined, transcript: next })
          setLoading(false)
          // The real message replaces its echo, and a queued message whose
          // turn has started stops waiting.
          setEchoes((current) => settleEchoes(current, sessionKey, next.events))
          setQueued((current) => dropStarted(current, sessionKey, next.events))
          // Watching a live turn is reading it.
          if (AppState.currentState === 'active') void markRead(sessionKey, throughOf(next.events, sessionRef.current?.updated_at), scope)
          // An older page is the same window, larger. When it holds the same
          // events, the transcript has no more history.
          if (message.reset && loadingOlder.current) {
            loadingOlder.current = false
            const before = historyBefore.current
            historyBefore.current = null
            if (before && next.events.length === before.count && next.events[0]?.ts === before.ts) {
              historyEnd.current = true
            }
          }
        }
        const status = message.status
        if (status) {
          setSession((current) => (current ? { ...current, status } : current))
        }
        setError('')
      } else if (message.type === 'error') {
        setError(message.message || '同步失败')
        if (message.status_code === 403 || message.status_code === 404) dropCachedHistory()
      }
    },
    onOpen: (send) => {
      setDrafts([])
      // The gateway knows "chat", "full" and empty; the default view is empty.
      send({
        op: 'watch', deltas: true,
        session: sessionKey,
        view: view === 'default' ? undefined : view,
        after: cursor.current,
        tail: windowSize.current,
      })
    },
  })

  useEffect(() => {
    // A first connect is not a reconnection; only one that lasts past a
    // moment is worth naming. The flag is also cleared here, so a screen that
    // recovers does not keep claiming to be syncing.
    const timer = setTimeout(() => setReconnecting(!connected && focused), 3000)
    return () => clearTimeout(timer)
  }, [connected, focused])

  useEffect(() => { streamConnected.current = connected }, [connected])
  const resultConnection = useMemo(() => ({ gateway, token, scope, session: ref, online: connected }), [gateway, token, scope, ref, connected])
  const resultMedia = useMemo(() => ({ connection: resultConnection, openImage: setOriginalImage }), [resultConnection])

  const load = useCallback(
    async (mode: 'initial' | 'silent') => {
      if (!valid || !token || hydratedView !== view) return
      const mine = ++seq.current
      const current = () => currentView.current === view
      if (mode === 'initial' && !transcriptRef.current) setLoading(true)
      const rowRequest = api.get(gateway, token, ref).then(row => {
        if (!current()) return row
        sessionRef.current = row
        setSession(row)
        setAuthorizedResults(true)
        if (!switched.current) {
          setSessionModel(row.model ?? '')
          setSessionEffort(row.effort ?? '')
        }
        switched.current = false
        if (transcriptRef.current) saveConversation(scope, sessionKey, view, { row, transcript: transcriptRef.current })
        return row
      })
      try {
        if (mode === 'initial' && streamConnected.current && transcriptRef.current) {
          await rowRequest
          return
        }
        const [row, tr] = await Promise.all([
          rowRequest,
          api.events(gateway, token, ref, view, windowSize.current),
        ])
        if (!current() || mine !== seq.current) return
        transcriptRef.current = tr
        cursor.current = tr.next_cursor ?? 0
        setTranscript(tr)
        saveConversation(scope, sessionKey, view, { row, transcript: tr })
        setEchoes((old) => settleEchoes(old, sessionKey, tr.events))
        setQueued((old) => dropStarted(old, sessionKey, tr.events))
        if (AppState.currentState === 'active' && visibleTurns.current === viewport.current) {
          void markRead(sessionKey, throughOf(tr.events, row.updated_at), scope)
        }
        setError('')
        streamSend({
          op: 'watch', deltas: true, session: sessionKey, view: view === 'default' ? undefined : view,
          tail: windowSize.current, reset: true,
        })
      } catch (caught) {
        if (!current()) return
        if (caught instanceof ApiError && caught.status === 401) void signOut()
        if (caught instanceof ApiError && (caught.status === 403 || caught.status === 404)) dropCachedHistory()
        if (mine === seq.current || !transcriptRef.current) setError(errorMessage(caught))
      } finally {
        if (current()) setLoading(false)
      }
    },
    [valid, gateway, token, ref, view, hydratedView, sessionKey, streamSend, signOut, scope, dropCachedHistory],
  )

  const refresh = useCallback(async () => {
    setRefreshing(true)
    try {
      await load('silent')
    } finally {
      setRefreshing(false)
    }
  }, [load])

  // loadOlder reads the page above the one on screen. A connected socket asks
  // for the same watch with a bigger tail and a reset, so the server's window
  // and the client's stay the same size; without a socket the page is fetched
  // over HTTP. Either way the list anchors on the content under the finger.
  const loadOlder = useCallback(async () => {
    if (!valid || !token || loadingOlder.current || historyEnd.current) return
    const next = Math.min(windowSize.current * 2, maxWindow)
    if (next === windowSize.current) {
      historyEnd.current = true
      return
    }
    const mine = ++olderSeq.current
    loadingOlder.current = true
    historyBefore.current = {
      ts: transcriptRef.current?.events[0]?.ts,
      count: transcriptRef.current?.events.length ?? 0,
    }
    windowSize.current = next
    if (connected) {
      streamSend({
        op: 'watch', deltas: true,
        session: sessionKey,
        view: view === 'default' ? undefined : view,
        after: 0,
        tail: next,
        reset: true,
      })
      // A socket that dropped between the ask and the answer must not leave
      // the list unable to ask again.
      setTimeout(() => {
        if (olderSeq.current === mine) loadingOlder.current = false
      }, 5000)
      return
    }
    try {
      const tr = await api.events(gateway, token, ref, view, next)
      if (mine !== olderSeq.current || currentView.current !== view) return
      const before = historyBefore.current
      historyBefore.current = null
      if (mine === olderSeq.current) loadingOlder.current = false
      if (before && tr.events.length === before.count && tr.events[0]?.ts === before.ts) {
        historyEnd.current = true
        return
      }
      transcriptRef.current = tr
      cursor.current = tr.next_cursor ?? 0
      setTranscript(tr)
      saveConversation(scope, sessionKey, view, { row: sessionRef.current ?? undefined, transcript: tr })
    } catch (caught) {
      if (mine === olderSeq.current) {
        loadingOlder.current = false
        windowSize.current = next / 2
      }
      if (caught instanceof ApiError && caught.status === 401) void signOut()
    }
  }, [valid, token, connected, gateway, ref, view, sessionKey, streamSend, signOut, scope])

  useFocusEffect(
    useCallback(() => {
      void load('initial')
      return undefined
    }, [load]),
  )

  useEffect(() => {
    if (!focused || !valid || !token || connected) return
    const tick = setInterval(() => void load('silent'), 15000)
    return () => clearInterval(tick)
  }, [focused, valid, token, connected, load])

  useEffect(() => {
    if (!valid || !token || !ref.machine) return
    let active = true
    let refreshed = false
    void readCache<MachineInfo>(scope, 'catalog', ref.machine).then(info => {
      if (active && !refreshed && info) setMachineInfo(info)
    })
    api.machine(gateway, token, ref.machine).then(info => {
      refreshed = true
      if (active) {
        setMachineInfo(info)
        writeCache(scope, 'catalog', info, ref.machine, 100)
      }
    }).catch(caught => {
      if (active && caught instanceof ApiError && caught.status === 401) void signOut()
    })
    return () => { active = false }
  }, [valid, gateway, token, ref.machine, signOut, scope])

  const live = {
    status: transcript?.status || session?.status || '',
    incomplete_reason: session?.incomplete_reason,
  }
  const tone = statusTone(live)

  // The transcript is read one turn at a time. A push leaves the earlier
  // turns' events untouched, and a memoized row compares by them, so only the
  // turn that grew re-renders.
  const turns = useMemo(() => {
    const events = [...(transcript?.events ?? [])]
    const completed = new Set(events.flatMap(event => event.stream_id ? [event.stream_id] : []))
    if (connected && focused) {
      for (const draft of drafts) {
        if (!draft.stream_id || completed.has(draft.stream_id)) continue
        const type = draft.type === 'assistant_delta' ? 'assistant' : draft.type === 'thinking_delta' ? 'thinking' : ''
        if (type) events.push({ ...draft, type })
      }
    }
    // Pending calls are the calls whose result is not on this page; a call
    // that is already an event is that same call, not a second one.
    const shown = new Set(events.map((event) => event.call_id).filter(Boolean))
    for (const pending of transcript?.pending ?? []) {
      if (pending.call_id && shown.has(pending.call_id)) continue
      events.push(pending)
    }
    return buildTurns(events, live.status)
  }, [transcript, live.status, drafts, connected, focused])

  // The catalog comes from the machine that runs the session. Its CLI also
  // says which efforts it accepts; a model's own list wins when it has one.
  const catalog = machineInfo?.models?.[ref.engine]
  const models = catalog?.models ?? []
  const cli = machineInfo?.clis?.find((item) => item.cli === ref.engine)
  const selectedModel = modelChoice || sessionModel || catalog?.default || ''
  const selectedInfo = models.find((model) => model.id === selectedModel)
  const modelOptions: ModelInfo[] = [...models]
  if (selectedModel && !modelOptions.some((model) => model.id === selectedModel)) {
    modelOptions.unshift({ id: selectedModel, name: selectedModel })
  }
  const efforts = selectedInfo?.efforts?.length
    ? selectedInfo.efforts
    : (cli?.capabilities?.efforts ?? [])
  const effortOptions = [...efforts]
  if (effortChoice && !effortOptions.includes(effortChoice)) effortOptions.push(effortChoice)
  const modelLabel = selectedModel
    ? (models.find((model) => model.id === selectedModel)?.name || selectedModel)
    : '默认'
  const effortText = effortChoice || sessionEffort

  function chooseModel(id: string) {
    setModelPick({ session: sessionKey, value: id })
    const next = models.find((model) => model.id === id)
    const accepted = next?.efforts?.length
      ? next.efforts
      : (cli?.capabilities?.efforts ?? [])
    if (accepted.length && effortChoice && !accepted.includes(effortChoice)) {
      setEffortPick({ session: sessionKey, value: '' })
    }
    setPicker(null)
  }

  function steerCapable(changed: boolean): boolean {
    // Pictures and a model or effort change belong to a turn of their own:
    // the running process was started without them.
    if (changed) return false
    const mode = machineInfo?.clis?.find((item) => item.cli === ref.engine)?.capabilities?.steer
    // An engine that only queues input runs the message as its next turn.
    return mode !== 'queued' && mode !== 'none'
  }

  function dropQueued(turnID: string) {
    setQueued((current) =>
      current.session === sessionKey
        ? { session: sessionKey, items: current.items.filter((item) => item.turnID !== turnID) }
        : current,
    )
  }

  async function send(text: string, queue: boolean, images: DraftImage[]): Promise<boolean> {
    if (sendingNow.current) return false
    sendingNow.current = true
    const model = modelChoice && modelChoice !== sessionModel ? modelChoice : undefined
    const effort = effortChoice && effortChoice !== sessionEffort ? effortChoice : undefined
    // Queueing only means something while a turn runs; otherwise the message
    // starts the next turn anyway.
    const useQueue = (queue || images.length > 0) && managed && running
    const attempt = imageSend(imageAttempt.current, [gateway, scope, sessionKey, text, modelChoice, effortChoice, queue], images)
    attempt.sendOptions ??= { queue: useQueue, model, effort }
    imageAttempt.current = attempt
    const echo: Echo = {
      id: nextEcho.current++,
      requestID: attempt.id,
      text,
      at: new Date().toISOString(),
      after: throughOf(transcriptRef.current?.events ?? []),
      images,
    }
    setEchoes((current) => ({
      session: sessionKey,
      items: [...(current.session === sessionKey ? current.items.filter(item => item.requestID !== attempt.id) : []), echo],
    }))
    setSending(true)
    setSendError('')
    setNotice('')
    let unknown = false
    try {
      const ids = await uploadImages(gateway, token, ref.machine, images, attempt)
      const { result } = await api.send(gateway, token, ref, text, {
        ...attempt.sendOptions,
        attachment_ids: ids,
        request_id: attempt.id,
      }).catch(async caught => {
        if (!(caught instanceof ApiError) || (caught.status !== 0 && caught.status < 500)) throw caught
        const receipt = await api.sendReceipt(gateway, token, ref, attempt.id).catch(() => undefined)
        if (receipt?.state === 'accepted' && receipt.result) return { result: receipt.result }
        if (receipt?.state === 'rejected') throw new Error(receipt.failure || '归属机器拒绝了这条消息')
        if (caught.status !== 502 || receipt?.state === 'pending') unknown = true
        throw caught
      })
      imageAttempt.current = null
      // The daemon keeps the switch with the session from here on, so the
      // pickers go back to showing the session's setting. Sending a pick that
      // was already applied would re-pin a model the user chose once.
      setSessionModel(modelChoice || sessionModel)
      setSessionEffort(effortChoice || sessionEffort)
      setModelPick({ session: sessionKey, value: '' })
      setEffortPick({ session: sessionKey, value: '' })
      switched.current = !!model || !!effort
      atBottom.current = true
      if (result.mode === 'queued' && result.turn_id) {
        // A queued message is not in the transcript yet; it belongs in the
        // queue rows above the composer, where it can be steered or taken
        // back, rather than as a sending bubble.
        const turnID = result.turn_id
        setEchoes((current) => ({
          session: sessionKey,
          items:
            current.session === sessionKey
              ? current.items.filter((item) => item.id !== echo.id)
              : [],
        }))
        setQueued((current) => dropStarted({
          session: sessionKey,
          items: [
            ...(current.session === sessionKey ? current.items : []),
            { turnID, text, images, steerable: steerCapable(!!model || !!effort || images.length > 0) },
          ],
        }, sessionKey, transcriptRef.current?.events ?? []))
      } else {
        setEchoes(current => settleEchoes({ session: sessionKey, items: current.items.map(item =>
          item.id === echo.id ? { ...item, accepted: true, turnID: result.turn_id } : item,
        ) }, sessionKey, transcriptRef.current?.events ?? []))
      }
      await load('silent')
      return true
    } catch (caught) {
      setEchoes((current) => ({
        session: sessionKey,
        items: current.session !== sessionKey ? [] : unknown
          ? current.items.map(item => item.id === echo.id ? { ...item, unknown: true } : item)
          : current.items.filter(item => item.id !== echo.id),
      }))
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(unknown ? '发送结果未知，可用原内容重试查询回执。' : errorMessage(caught))
      return false
    } finally {
      sendingNow.current = false
      setSending(false)
    }
  }

  async function steerQueued(item: Queued) {
    setSending(true)
    setSendError('')
    setNotice('')
    try {
      const { result } = await api.steer(gateway, token, ref, item.turnID)
      switch (result.mode) {
        case 'steered':
          dropQueued(item.turnID)
          setNotice('已加入当前回合')
          break
        case 'done':
          // The turn ran while the press was on its way.
          dropQueued(item.turnID)
          setNotice('这条消息已经运行过了')
          break
        case 'queued':
          setNotice('当前回合已结束，这条消息会作为下一轮运行')
          break
        default:
          setNotice('没有加入当前回合，消息仍在队列')
      }
      await load('silent')
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
    } finally {
      setSending(false)
    }
  }

  async function takeBackQueued(item: Queued) {
    setSending(true)
    setSendError('')
    try {
      await api.removeQueued(gateway, token, ref, item.turnID)
      dropQueued(item.turnID)
      await load('silent')
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
    } finally {
      setSending(false)
    }
  }

  async function command(kind: 'cancel' | 'stop') {
    setMenuOpen(false)
    setSending(true)
    setSendError('')
    try {
      if (kind === 'stop') await api.stop(gateway, token, ref)
      else await api.cancel(gateway, token, ref)
      await load('silent')
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
    } finally {
      setSending(false)
    }
  }

  function confirmCommand(kind: 'cancel' | 'stop') {
    const stopping = kind === 'stop'
    Alert.alert(
      stopping ? '停止会话？' : '取消当前回合？',
      stopping ? 'agent 进程会结束，之后仍可续聊。' : '只结束当前回合，会话和记录保留。',
      [
        { text: '返回', style: 'cancel' },
        {
          text: stopping ? '停止' : '取消回合',
          style: 'destructive',
          onPress: () => void command(kind),
        },
      ],
    )
  }

  async function toggleArchive() {
    setMenuOpen(false)
    setSending(true)
    setSendError('')
    try {
      await api.archive(gateway, token, ref, !session?.archived)
      router.back()
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
    } finally {
      setSending(false)
    }
  }

  // A different conversation starts over: follow its end and forget that the
  // previous one was scrolled. Without this the flag would leak across routes.
  useEffect(() => {
    atBottom.current = true
    userMoved.current = false
    windowSize.current = 200
    historyEnd.current = false
    loadingOlder.current = false
    historyBefore.current = null
    switched.current = false
  }, [sessionKey])

  function jumpToLatest() {
    atBottom.current = true
    userMoved.current = false
    setJumpAt(null)
    listRef.current?.scrollToEnd({ animated: true })
  }

  if (!valid) return <Redirect href="/" />
  if (!token) return <Redirect href="/settings" />

  const heading = session ? title(session) : (params.title ?? '会话')
  const subtitle = [ref.engine, ref.machine, session?.model].filter(Boolean).join(' · ')
  const readOnly = completionOnly(ref)
  const managed = !readOnly && !!session?.managed_id
  const running = isLive(live)
  const queuedItems = queued.session === sessionKey ? queued.items : []

  return (
    <View style={{ flex: 1, backgroundColor: c.canvas }}>
      <View
        style={[
          styles.top,
          {
            paddingTop: insets.top,
            backgroundColor: c.canvas,
            borderBottomColor: c.border,
          },
        ]}
      >
        <View style={styles.topRow}>
          <Pressable
            onPress={() => router.back()}
            hitSlop={8}
            accessibilityRole="button"
            accessibilityLabel="返回"
            style={({ pressed }) => [
              styles.iconButton,
              { backgroundColor: pressed ? c.hover : 'transparent' },
            ]}
          >
            <ChevronLeft size={23} color={c.text} strokeWidth={1.8} />
          </Pressable>
          <View style={{ flex: 1, gap: 1 }}>
            <Text style={[styles.h1, { color: c.text }]} numberOfLines={1}>
              {heading}
            </Text>
            <Text style={[styles.sub, { color: c.muted }]} numberOfLines={1}>
              {subtitle}
            </Text>
          </View>
          <Pressable
            onPress={() => setMenuOpen(true)}
            hitSlop={8}
            accessibilityRole="button"
            accessibilityLabel="更多"
            style={({ pressed }) => [
              styles.iconButton,
              { backgroundColor: pressed ? c.hover : 'transparent' },
            ]}
          >
            <Ellipsis size={20} color={c.text} strokeWidth={1.8} />
          </Pressable>
        </View>

        <View style={styles.statusRow}>
          <StatusDot tone={tone} c={c} />
          <Text style={[styles.statusText, { color: toneColor(c, tone) }]}>
            {statusLabel(live)}
          </Text>
          {session?.cwd ? (
            <Text style={[styles.cwd, { color: c.muted }]} numberOfLines={1}>
              {shortPath(session.cwd)}
            </Text>
          ) : (
            <View style={{ flex: 1 }} />
          )}
          {reconnecting && !connected ? (
            <Text style={[styles.sync, { color: c.muted }]}>同步中…</Text>
          ) : null}
          <Segmented
            value={view}
            onChange={setView}
            options={[
              { value: 'default', label: '对话' },
              { value: 'full', label: '工具' },
            ]}
          />
        </View>
        {session && !readOnly ? <SessionAgents session={session} scope={scope} /> : null}
      </View>

      <KeyboardAvoidingView
        style={{ flex: 1 }}
        behavior={Platform.OS === 'ios' ? 'padding' : undefined}
      >
        <View style={{ flex: 1 }}>
          {loading && !transcript ? (
            <ActivityIndicator style={{ marginTop: 40 }} color={c.muted} />
          ) : error && !transcript ? (
            <View style={styles.failure}>
              <Text style={[styles.failureText, { color: c.danger }]}>{error}</Text>
              <Pressable
                onPress={() => void load('initial')}
                style={[styles.retry, { borderColor: c.border }]}
              >
                <Text style={{ color: c.text, fontSize: 13 }}>重试</Text>
              </Pressable>
            </View>
          ) : (
            <ResultMediaContext.Provider value={authorizedResults ? resultMedia : null}>
            <FlatList
              ref={listRef}
              data={turns}
              onViewableItemsChanged={onVisible}
              keyExtractor={(item) => item.key}
              renderItem={({ item }) => <TurnRow turn={item} result={item.id ? turnResults.get(item.id) : undefined} />}
              ListHeaderComponent={
                error ? (
                  <Text style={[styles.banner, { color: c.danger, backgroundColor: c.sidebar }]}>
                    {error}
                  </Text>
                ) : undefined
              }
              ListEmptyComponent={
                <Text style={[styles.empty, { color: c.muted }]}>还没有消息</Text>
              }
              ListFooterComponent={
                <>
                  {echoes.session === sessionKey
                    ? echoes.items.map((echo) => (
                        <EchoRow key={echo.id} text={echo.text} at={echo.at} images={echo.images} state={echo.accepted ? "已接受" : echo.unknown ? "发送结果未知" : "发送中"} />
                      ))
                    : null}
                  <UsageFooter events={transcript?.events ?? []} />
                </>
              }
              contentContainerStyle={styles.listContent}
              refreshControl={
                <RefreshControl
                  refreshing={refreshing}
                  onRefresh={() => void refresh()}
                  tintColor={c.muted}
                />
              }
              keyboardShouldPersistTaps="handled"
              keyboardDismissMode="interactive"
              onLayout={() => {
                if (!userMoved.current) listRef.current?.scrollToEnd({ animated: false })
              }}
              // An older page is added above the view; keeping the visible
              // entry in place is what stops the transcript jumping.
              maintainVisibleContentPosition={{ minIndexForVisible: 0 }}
              onContentSizeChange={() => {
                if (!userMoved.current || atBottom.current) {
                  listRef.current?.scrollToEnd({ animated: false })
                }
              }}
              onScrollBeginDrag={() => {
                userMoved.current = true
              }}
              onScroll={(event) => {
                const { contentOffset, contentSize, layoutMeasurement } = event.nativeEvent
                if (!userMoved.current) return
                const distance =
                  contentSize.height - contentOffset.y - layoutMeasurement.height
                atBottom.current = distance < 80
                setJumpAt(distance >= 80 ? sessionKey : null)
                // Near the top, read the page above.
                if (contentOffset.y < 160) void loadOlder()
              }}
              scrollEventThrottle={100}
            />
            </ResultMediaContext.Provider>
          )}

          {showJump ? (
            <Pressable
              onPress={jumpToLatest}
              style={[styles.jump, { backgroundColor: c.accent }]}
              accessibilityRole="button"
            >
              <ArrowDown size={13} color={c.accentText} strokeWidth={2} />
              <Text style={{ color: c.accentText, fontSize: 12 }}>回到最新</Text>
            </Pressable>
          ) : null}
        </View>

        {queuedItems.length ? (
          <View style={[styles.queue, { borderTopColor: c.border }]}>
            {queuedItems.map((item) => (
              <View
                key={item.turnID}
                style={[styles.queueRow, { backgroundColor: c.sidebar, borderColor: c.border }]}
              >
                <Text style={[styles.queueTag, { color: c.muted }]}>已排队</Text>
                <Text style={[styles.queueText, { color: c.text }]} numberOfLines={1}>
                  {item.text || `${item.images.length} 张图片`}
                </Text>
                {item.steerable ? (
                  <Pressable
                    onPress={() => void steerQueued(item)}
                    disabled={sending}
                    hitSlop={8}
                    accessibilityRole="button"
                    accessibilityLabel="把这条消息加入正在运行的回合"
                  >
                    <Text style={[styles.queueAction, { color: c.accent }]}>转入当前</Text>
                  </Pressable>
                ) : (
                  <Text style={[styles.queueAction, { color: c.muted }]}>需单独一轮</Text>
                )}
                <Pressable
                  onPress={() => void takeBackQueued(item)}
                  disabled={sending}
                  hitSlop={8}
                  accessibilityRole="button"
                  accessibilityLabel="撤回排队消息"
                >
                  <Text style={[styles.queueAction, { color: c.danger }]}>撤回</Text>
                </Pressable>
              </View>
            ))}
          </View>
        ) : null}

        {!readOnly && (
          <Composer
            sending={sending}
            canQueue={managed && running}
            error={sendError}
            notice={notice}
            modelLabel={models.length ? `模型 ${modelLabel}` : undefined}
            effortLabel={efforts.length ? `思考 ${effortLabel(effortText || '默认')}` : undefined}
            onPickModel={() => setPicker('model')}
            onPickEffort={() => setPicker('effort')}
            onSend={send}
          />
        )}
        {managed && running && transcript && <AgentActions events={transcript.events}
          gateway={gateway} token={token} session={ref} />}
      </KeyboardAvoidingView>

      <Sheet visible={menuOpen} onClose={() => setMenuOpen(false)} title={heading}>
        <SheetSection>
          {managed && running ? (
            <MenuRow
              label="取消当前回合"
              detail="只结束这一轮，保留会话和记录"
              icon={<CircleSlash size={17} color={c.text} strokeWidth={1.7} />}
              onPress={() => {
                setMenuOpen(false)
                confirmCommand('cancel')
              }}
            />
          ) : null}
          {managed && running ? (
            <MenuRow
              label="停止会话"
              detail="结束 agent 进程，之后仍可续聊"
              icon={<Square size={16} color={c.danger} strokeWidth={1.7} />}
              danger
              onPress={() => {
                setMenuOpen(false)
                confirmCommand('stop')
              }}
            />
          ) : null}
          {!readOnly && !running && session && Platform.OS !== 'web' && (
            <MenuRow
              label="打开终端"
              detail="在会话所在机器接管原生 CLI"
              icon={<Terminal size={17} color={c.text} strokeWidth={1.7} />}
              onPress={() => {
                setMenuOpen(false)
                setTerminalOpen(true)
              }}
            />
          )}
          {!readOnly && (
            <MenuRow
              label={session?.archived ? '取消归档' : '归档会话'}
              detail={session?.archived ? undefined : '从列表移出，记录仍然保留'}
              icon={<Archive size={17} color={c.text} strokeWidth={1.7} />}
              onPress={() => void toggleArchive()}
            />
          )}
          {session && !readOnly && (
            <>
              <MenuRow label="为当前会话设定时任务" onPress={() => {
                setMenuOpen(false)
                router.push({ pathname: '/workflows', params: { machine: session.machine, engine: session.engine, nativeID: session.native_id } })
              }} />
              <MenuRow label="GitHub PR" onPress={() => {
                setMenuOpen(false)
                router.push({ pathname: '/workflows', params: { mode: 'pull', machine: session.machine, engine: session.engine, nativeID: session.native_id } })
              }} />
            </>
          )}
          <MenuRow
            label="刷新"
            detail={session ? `更新于 ${clock(session.updated_at)}` : undefined}
            icon={<RefreshCw size={17} color={c.text} strokeWidth={1.7} />}
            onPress={() => {
              setMenuOpen(false)
              void load('initial')
            }}
          />
        </SheetSection>
      </Sheet>

      {terminalOpen && token && <RemoteTerminal gateway={gateway} token={token} session={ref} onClose={closeTerminal} />}

      <Sheet visible={picker === 'model'} onClose={() => setPicker(null)} title="选择模型">
        <ScrollView style={{ maxHeight: 460 }} contentContainerStyle={{ paddingBottom: 4 }}>
          <SheetSection>
            {modelOptions.length ? (
              modelOptions.map((model) => (
                <MenuRow
                  key={model.id}
                  label={model.name || model.id}
                  detail={model.name && model.name !== model.id ? model.id : undefined}
                  selected={model.id === selectedModel}
                  onPress={() => chooseModel(model.id)}
                />
              ))
            ) : (
              <MenuRow
                label="没有可切换的模型"
                detail="目标机器还没有上报模型列表"
                onPress={() => setPicker(null)}
              />
            )}
          </SheetSection>
        </ScrollView>
      </Sheet>

      <Sheet
        visible={picker === 'effort'}
        onClose={() => setPicker(null)}
        title="思考等级"
      >
        <SheetSection>
          {effortOptions.map((level) => (
            <MenuRow
              key={level}
              label={effortLabel(level)}
              detail={level}
              selected={level === effortText}
              onPress={() => {
                setEffortPick({ session: sessionKey, value: level })
                setPicker(null)
              }}
            />
          ))}
        </SheetSection>
      </Sheet>
      {originalImage && <OriginalImageModal connection={resultConnection} target={originalImage} onClose={() => setOriginalImage(undefined)} />}
    </View>
  )
}

const styles = StyleSheet.create({
  top: {
    borderBottomWidth: StyleSheet.hairlineWidth,
    paddingBottom: 8,
  },
  topRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 8,
    paddingTop: 4,
  },
  iconButton: {
    width: 36,
    height: 36,
    borderRadius: 18,
    alignItems: 'center',
    justifyContent: 'center',
  },
  h1: {
    fontSize: 16,
    lineHeight: 21,
    fontWeight: '600',
  },
  sub: {
    fontSize: 11,
    lineHeight: 15,
  },
  statusRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 16,
    paddingTop: 6,
  },
  statusText: {
    fontSize: 12,
  },
  sync: {
    fontSize: 10.5,
  },
  cwd: {
    flex: 1,
    fontSize: 11,
  },
  listContent: {
    paddingHorizontal: 14,
    paddingTop: 12,
    paddingBottom: 20,
  },
  banner: {
    marginBottom: 10,
    paddingHorizontal: 10,
    paddingVertical: 7,
    borderRadius: 8,
    fontSize: 12,
    overflow: 'hidden',
  },
  empty: {
    textAlign: 'center',
    fontSize: 13,
    marginTop: 40,
  },
  queue: {
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 12,
    paddingTop: 8,
    gap: 6,
  },
  queueRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    paddingHorizontal: 10,
    paddingVertical: 7,
  },
  queueTag: {
    fontSize: 10,
    fontWeight: '600',
  },
  queueText: {
    flex: 1,
    fontSize: 12,
  },
  queueAction: {
    fontSize: 11,
  },
  failure: {
    alignItems: 'center',
    marginTop: 48,
    gap: 14,
    paddingHorizontal: 32,
  },
  failureText: {
    fontSize: 13,
    textAlign: 'center',
  },
  retry: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 8,
    paddingHorizontal: 16,
    paddingVertical: 7,
  },
  jump: {
    position: 'absolute',
    alignSelf: 'center',
    bottom: 12,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 12,
    paddingVertical: 7,
    borderRadius: 16,
    shadowColor: '#000',
    shadowOpacity: 0.16,
    shadowRadius: 8,
    shadowOffset: { width: 0, height: 3 },
    elevation: 4,
  },
})
