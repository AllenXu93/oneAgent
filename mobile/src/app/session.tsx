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
  TextInput,
  View,
} from 'react-native'
import { Redirect, router, useFocusEffect, useLocalSearchParams } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { Archive, ArrowDown, ChevronDown, ChevronLeft, CircleSlash, Ellipsis, Pencil, RefreshCw, Square, Terminal, Wallet } from 'lucide-react-native'

import { CompletionTurn } from '@/components/CompletionTurn'
import { FilePreview } from '@/components/FilePreview'
import { RemoteTerminal } from '@/components/RemoteTerminal'
import { AgentActions } from '@/components/AgentActions'
import { completionKey, completionOnly, completionTarget, visibleTurns } from '@/lib/completions'
import { Composer } from '@/components/Composer'
import { ModelEffortSheets } from '@/components/ModelEffortSheets'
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
  type SessionCost,
  type Transcript,
  type TranscriptEvent,
  type TranscriptView,
} from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { deleteCache, historyKey, readCache, saveConversation, writeCache, type CachedConversation } from '@/lib/cache'
import { notificationScope } from '@/lib/completionDevice'
import { FileLinkContext } from '@/lib/fileLinkContext'
import type { FileTarget } from '@/lib/fileLinks'
import { hapticError, hapticSuccess } from '@/lib/haptics'
import {
  cacheHit,
  clock,
  effortLabel,
  isLive,
  money,
  shortPath,
  statusLabel,
  statusTone,
  title,
  tokenCount,
} from '@/lib/format'
import { applyTranscript } from '@/lib/stream'
import { useConversationStream } from '@/lib/gatewayStream'
import { dropStarted, settleEchoes, type Echo, type Queued } from '@/lib/echoes'
import { imageSend, uploadImages, type DraftImage, type ImageSend } from '@/lib/imageDrafts'
import { mergeResults, purgeResults, saveResult } from '@/lib/resultCache'
import { type TurnResult } from '@/lib/results'
import { loadSessionSpeed, saveSessionSpeed, supportsFast, type SessionSpeed } from '@/lib/session-speed'
import { useTheme } from '@/lib/theme'
import { forgetLocalTitle, loadTitles } from '@/lib/titles'
import { buildTurns, elapsedLabel, isLiveStatus, oneLine, type Turn } from '@/lib/turns'
import { markRead } from '@/lib/unread'

const conversationPageSize = 200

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
  const [fileTarget, setFileTarget] = useState<FileTarget | null>(null)
  const openFile = useCallback((target: FileTarget) => setFileTarget(target), [])
  const cwd = session?.cwd ?? ''
  const fileLinks = useMemo(() => (cwd ? { cwd, open: openFile } : null), [cwd, openFile])
  const [terminalOpen, setTerminalOpen] = useState(false)
  const closeTerminal = useCallback(() => setTerminalOpen(false), [])

  const [transcript, setTranscript] = useState<Transcript | null>(null)
  const [drafts, setDrafts] = useState<TranscriptEvent[]>([])
  const [turnResults, setTurnResults] = useState(() => new Map<string, TurnResult>())
  const [authorizedResults, setAuthorizedResults] = useState(true)
  const [originalImage, setOriginalImage] = useState<{ target: PictureTarget; gallery?: PictureTarget[] }>()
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
  const [stopping, setStopping] = useState(false)
  const stoppingNow = useRef(false)
  const [menuOpen, setMenuOpen] = useState(false)
  // The header is one line by default; the model, path and view switch live
  // in this disclosure, reopened only when the user wants them.
  const [detailsOpen, setDetailsOpen] = useState(false)
  // The session a message arrived in while the user was reading further up,
  // so the jump button can say there is something new. Keying it by session
  // hides the hint on a route change without an effect writing state.
  const [newAt, setNewAt] = useState<string | null>(null)
  // The session whose history the user scrolled away from. Keying it by the
  // session means a route change hides the button without an effect writing
  // state during the render that opened the new conversation.
  const [jumpAt, setJumpAt] = useState<string | null>(null)
  const [machineInfo, setMachineInfo] = useState<MachineInfo | null>(null)
  const [sessionModel, setSessionModel] = useState('')
  const [sessionEffort, setSessionEffort] = useState('')
  const [titles, setTitles] = useState<Record<string, string>>({})
  const [renameOpen, setRenameOpen] = useState(false)
  const [renameText, setRenameText] = useState('')
  // The price belongs to one session; storing its key keeps a slow answer for
  // the previous conversation from showing under the new one's header.
  const [cost, setCost] = useState<{ key: string; value: SessionCost | null } | null>(null)
  const [costOpen, setCostOpen] = useState(false)
  const costSeq = useRef(0)
  // A pick is a change for the next message, not the session's setting; it
  // clears once the message carries it. Keying it by session keeps one
  // conversation's pick from reaching another.
  const [modelPick, setModelPick] = useState<{ session: string; value: string }>({ session: '', value: '' })
  const [effortPick, setEffortPick] = useState<{ session: string; value: string }>({
    session: '',
    value: '',
  })
  const [speedPick, setSpeedPick] = useState<SessionSpeed | ''>('')
  const [speedReady, setSpeedReady] = useState(false)
  const speedChanged = useRef(false)
  const managedSpeedID = session?.managed_id
  const speedSessionLoaded = session != null

  useEffect(() => {
    if (!speedSessionLoaded || !scope || ref.engine !== 'codex' || speedChanged.current) return
    let active = true
    void loadSessionSpeed(scope, ref, managedSpeedID).then(speed => {
      if (!active || speedChanged.current) return
      setSpeedPick(speed)
      setSpeedReady(true)
    })
    return () => { active = false }
  }, [speedSessionLoaded, scope, ref, managedSpeedID])
  const [picker, setPicker] = useState<'model' | 'effort' | null>(null)

  const seq = useRef(0)
  const nextEcho = useRef(1)
  const imageAttempt = useRef<ImageSend | null>(null)
  const sendingNow = useRef(false)
  const listRef = useRef<FlatList<Turn>>(null)
  const [olderEvents, setOlderEvents] = useState<TranscriptEvent[]>([])
  const historyCursor = useRef(0)
  const loadingOlder = useRef(false)
  // The ref guards re-entry; the state lets the list header show the spinner.
  const [olderBusy, setOlderBusy] = useState(false)
  const olderSeq = useRef(0)
  const resetOlder = useCallback((before: number) => {
    olderSeq.current++
    loadingOlder.current = false
    setOlderBusy(false)
    historyCursor.current = before
    setOlderEvents([])
  }, [])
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
  const newBelow = newAt === sessionKey
  const modelChoice = modelPick.session === sessionKey ? modelPick.value : ''
  const effortChoice = effortPick.session === sessionKey ? effortPick.value : ''
  // What a reconnect resumes from, and the view the socket is subscribed to.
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
    historyCursor.current = 0
    loadingOlder.current = false
    void readCache<CachedConversation>(scope, 'history', historyKey(sessionKey, view)).then(cached => {
      if (!active) return
      resetOlder(cached?.transcript.previous_cursor ?? 0)
      setDrafts([])
      transcriptRef.current = cached?.transcript ?? null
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
  }, [scope, sessionKey, view, resetOlder])

  const dropCachedHistory = useCallback(() => {
    for (const choice of ['default', 'chat', 'full'] as const) {
      deleteCache(scope, 'history', historyKey(sessionKey, choice))
    }
    transcriptRef.current = null
    resetOlder(0)
    purgeResults(scope, sessionKey)
    setAuthorizedResults(false)
    setOriginalImage(undefined)
    setTurnResults(new Map())
    setTranscript(null)
    setLoading(false)
  }, [scope, sessionKey, resetOlder])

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
        // Streaming output is new content too; if the reader is further up,
        // the jump button should say so rather than just offer to scroll.
        if (userMoved.current && !atBottom.current) setNewAt(sessionKey)
        return
      }
      if (message.type === 'transcript') {
        if (message.reset) setDrafts([])
        seq.current++
        const previousCount = transcriptRef.current?.events.length ?? 0
        const next = applyTranscript(transcriptRef.current, message)
        if (next && next !== transcriptRef.current) {
          if (message.reset) {
            resetOlder(next.previous_cursor ?? 0)
          }
          setAuthorizedResults(true)
          transcriptRef.current = next
          setTranscript(next)
          // A reset is a view change, not a new turn; only real growth while
          // the reader is scrolled away earns the "new messages" hint.
          if (!message.reset && userMoved.current && !atBottom.current && next.events.length > previousCount) {
            setNewAt(sessionKey)
          }
          saveConversation(scope, sessionKey, view, { row: sessionRef.current ?? undefined, transcript: next })
          setLoading(false)
          // The real message replaces its echo, and a queued message whose
          // turn has started stops waiting.
          setEchoes((current) => settleEchoes(current, sessionKey, next.events))
          setQueued((current) => dropStarted(current, sessionKey, next.events))
          // Watching a live turn is reading it.
          if (AppState.currentState === 'active') {
            void markRead(sessionKey, throughOf(next.events, sessionRef.current?.updated_at), scope, { gateway, token, ref })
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
        // Refresh the indexed window on reconnect, including any earlier
        // turns whose membership or positions changed while offline.
        reset: true,
        tail: conversationPageSize,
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
  const resultConnection = useMemo(() => ({ gateway, token, scope, session: ref, online: connected, turnResults }), [gateway, token, scope, ref, connected, turnResults])
  const resultMedia = useMemo(() => ({
    connection: resultConnection,
    openImage: (target: PictureTarget, gallery?: PictureTarget[]) => setOriginalImage({ target, gallery }),
  }), [resultConnection])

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
          api.events(gateway, token, ref, view, conversationPageSize, {}),
        ])
        if (!current() || mine !== seq.current) return
        const previous = transcriptRef.current
        if (!previous || previous.previous_cursor !== tr.previous_cursor || previous.events[0]?.message_id !== tr.events[0]?.message_id) {
          resetOlder(tr.previous_cursor ?? 0)
        }
        transcriptRef.current = tr
        setTranscript(tr)
        saveConversation(scope, sessionKey, view, { row, transcript: tr })
        setEchoes((old) => settleEchoes(old, sessionKey, tr.events))
        setQueued((old) => dropStarted(old, sessionKey, tr.events))
        if (AppState.currentState === 'active' && visibleTurns.current === viewport.current) {
          void markRead(sessionKey, throughOf(tr.events, row.updated_at), scope, { gateway, token, ref })
        }
        setError('')
        streamSend({
          op: 'watch', deltas: true, session: sessionKey, view: view === 'default' ? undefined : view,
          tail: conversationPageSize, reset: true,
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
    [valid, gateway, token, ref, view, hydratedView, sessionKey, streamSend, signOut, scope, dropCachedHistory, resetOlder],
  )

  const refresh = useCallback(async () => {
    setRefreshing(true)
    try {
      await load('silent')
    } finally {
      setRefreshing(false)
    }
  }, [load])

  const loadOlder = useCallback(async () => {
    let before = historyCursor.current
    if (!valid || !token || !before || loadingOlder.current) return
    const mine = ++olderSeq.current
    loadingOlder.current = true
    setOlderBusy(true)
    try {
      // A 200-event page can consist entirely of events hidden by this view.
      let page: Transcript
      do {
        page = await api.events(gateway, token, ref, view, conversationPageSize, { before })
        if (mine !== olderSeq.current || currentView.current !== view) return
        if (page.previous_cursor === before || page.next_cursor === before) return
        if (page.events.length && !page.events[0].position && page.next_cursor > before) return
        before = page.previous_cursor ?? 0
        historyCursor.current = before
      } while (page.events.length === 0 && before > 0)
      setOlderEvents(previous => [...page.events, ...previous])
      const updates = page.result_summaries ?? []
      if (updates.length) {
        for (const update of updates) saveResult(scope, sessionKey, update.turn_id, update.result)
        setTurnResults(current => mergeResults(current, updates))
      }
    } catch (caught) {
      if (mine !== olderSeq.current) return
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      if (caught instanceof ApiError && caught.status === 409) void load('silent')
      if (caught instanceof ApiError && (caught.status === 403 || caught.status === 404)) dropCachedHistory()
    } finally {
      if (mine === olderSeq.current) {
        loadingOlder.current = false
        setOlderBusy(false)
      }
    }
  }, [valid, token, gateway, ref, view, sessionKey, signOut, scope, load, dropCachedHistory])

  useEffect(() => {
    if (transcript?.events.length === 0 && olderEvents.length === 0 && historyCursor.current > 0) {
      void loadOlder()
    }
  }, [transcript, olderEvents.length, loadOlder])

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

  useEffect(() => {
    let live = true
    void loadTitles().then((saved) => {
      if (live) setTitles(saved)
    })
    return () => { live = false }
  }, [sessionKey])

  const loadCost = useCallback(() => {
    if (!valid || !token) return
    const mine = ++costSeq.current
    // An older gateway has no priced endpoint; the conversation still works
    // and the header simply carries no estimate.
    void api.sessionCost(gateway, token, ref).then((next) => {
      if (mine === costSeq.current) setCost({ key: sessionKey, value: next })
    }).catch(() => {
      if (mine === costSeq.current) setCost({ key: sessionKey, value: null })
    })
  }, [valid, gateway, token, ref, sessionKey])

  // The watched transcript owns the turn state once it arrives.
  const sessionStatus = session?.status
  const liveStatus = transcript?.status || sessionStatus || ''
  const live = { status: liveStatus, incomplete_reason: session?.incomplete_reason }
  const tone = statusTone(live)

  // The transcript is read one turn at a time. A push leaves the earlier
  // turns' events untouched, and a memoized row compares by them, so only the
  // turn that grew re-renders.
  const turns = useMemo(() => {
    const events = [...olderEvents, ...(transcript?.events ?? [])]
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
    return buildTurns(events, transcript?.status || sessionStatus || '')
  }, [olderEvents, transcript, sessionStatus, drafts, connected, focused])

  useEffect(() => {
    void loadCost()
    if (!isLiveStatus(liveStatus)) return
    // A running turn spends as it works; a slow poll keeps the header honest
    // without fetching for every streamed delta.
    const timer = setInterval(loadCost, 15000)
    return () => clearInterval(timer)
  }, [liveStatus, loadCost])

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
  const canFast = ref.engine === 'codex' && speedReady && supportsFast(catalog, selectedModel)
  const serviceTier = ref.engine === 'codex' && (canFast || !machineInfo) ? speedPick : ''

  function toggleFast() {
    const speed = speedPick === 'priority' ? 'default' : 'priority'
    speedChanged.current = true
    setSpeedPick(speed)
    void saveSessionSpeed(scope, ref, speed).catch(() => setSendError('无法保存续聊速度'))
  }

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
    if (ref.engine === 'codex' && !speedReady) {
      setSendError('正在读取会话速度配置，请稍后发送')
      return false
    }
    sendingNow.current = true
    const model = modelChoice && modelChoice !== sessionModel ? modelChoice : undefined
    const effort = effortChoice && effortChoice !== sessionEffort ? effortChoice : undefined
    const tier = serviceTier || undefined
    // Queueing only means something while a turn runs; otherwise the message
    // starts the next turn anyway.
    const useQueue = (queue || images.length > 0) && managed && running
    const attempt = imageSend(imageAttempt.current, [gateway, scope, sessionKey, text, modelChoice, effortChoice, tier ?? '', queue], images)
    attempt.sendOptions ??= { queue: useQueue, model, effort, ...(tier ? { service_tier: tier } : {}) }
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
            { turnID, text, images, steerable: steerCapable(!!model || !!effort || !!tier || images.length > 0) },
          ],
        }, sessionKey, transcriptRef.current?.events ?? []))
        if (tier) {
          void api.queue(gateway, token, ref).then(({ result: pending }) => {
            const state = pending?.find(item => item.turn_id === turnID)
            if (!state) return
            setQueued(current => current.session === sessionKey ? {
              ...current,
              items: current.items.map(item => item.turnID === turnID ? { ...item, steerable: state.steerable } : item),
            } : current)
          }).catch(() => {})
        }
      } else {
        setEchoes(current => settleEchoes({ session: sessionKey, items: current.items.map(item =>
          item.id === echo.id ? { ...item, accepted: true, turnID: result.turn_id } : item,
        ) }, sessionKey, transcriptRef.current?.events ?? []))
      }
      await load('silent')
      hapticSuccess()
      return true
    } catch (caught) {
      hapticError()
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

  const runningTurn = turns.at(-1)
  const runningTurnID = runningTurn?.running && !runningTurn.id?.startsWith('history_') ? runningTurn.id : undefined

  async function command(kind: 'cancel' | 'stop', turnID?: string) {
    if (stoppingNow.current) return
    stoppingNow.current = true
    setMenuOpen(false)
    setStopping(true)
    setSendError('')
    try {
      if (kind === 'stop') await api.stop(gateway, token, ref)
      else await api.cancel(gateway, token, ref, turnID)
      await load('silent')
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
    } finally {
      stoppingNow.current = false
      setStopping(false)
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
          onPress: () => void command(kind, runningTurnID),
        },
      ],
    )
  }

  async function saveTitle(name: string) {
    if (!session) return
    setSendError('')
    try {
      const wanted = name.trim()
      const changed = wanted || session.custom_title
        ? await api.rename(gateway, token, ref, wanted)
        : null
      await forgetLocalTitle(session)
      setTitles(await loadTitles())
      setRenameOpen(false)
      const shared = changed?.result.title
      if (shared !== undefined) {
        setSession(current => current && refOf(current) === sessionKey
          ? { ...current, title: shared || current.original_title, custom_title: shared || undefined }
          : current)
      }
    } catch (error) {
      setRenameOpen(false)
      setSendError(errorMessage(error))
    }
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
    switched.current = false
  }, [sessionKey])

  function jumpToLatest() {
    atBottom.current = true
    userMoved.current = false
    setJumpAt(null)
    setNewAt(null)
    listRef.current?.scrollToEnd({ animated: true })
  }

  if (!valid) return <Redirect href="/" />
  if (!token) return <Redirect href="/settings" />

  const override = session?.custom_title || titles[sessionKey]
  const sessionCost = cost?.key === sessionKey ? cost.value : null
  const heading = override || (session ? title(session) : (params.title ?? '会话'))
  const subtitle = [ref.engine, ref.machine, session?.model].filter(Boolean).join(' · ')
  const readOnly = completionOnly(ref)
  const managed = !readOnly && !!session?.managed_id
  const running = isLive({ ...live, status: liveStatus })
  const queuedItems = queued.session === sessionKey ? queued.items : []
  const currentTurn = turns.length ? turns[turns.length - 1] : undefined
  const liveTurn = running && currentTurn?.running ? currentTurn : undefined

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
          <Pressable
            onPress={() => setDetailsOpen((value) => !value)}
            accessibilityRole="button"
            accessibilityState={{ expanded: detailsOpen }}
            accessibilityLabel={`${heading}，${detailsOpen ? '收起' : '展开'}会话详情`}
            style={({ pressed }) => [
              styles.titleButton,
              { backgroundColor: pressed ? c.hover : 'transparent' },
            ]}
          >
            <Text style={[styles.h1, { color: c.text }]} numberOfLines={1}>
              {heading}
            </Text>
            <ChevronDown
              size={16}
              color={c.muted}
              strokeWidth={1.8}
              style={{ transform: [{ rotate: detailsOpen ? '180deg' : '0deg' }] }}
            />
          </Pressable>
          <View style={styles.statusChip}>
            <StatusDot tone={tone} c={c} />
            <Text style={[styles.statusText, { color: toneColor(c, tone) }]} numberOfLines={1}>
              {statusLabel({ ...live, status: liveStatus })}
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

        {detailsOpen ? (
          <View style={styles.details}>
            <Text style={[styles.sub, { color: c.muted }]} numberOfLines={1}>
              {subtitle}
            </Text>
            <View style={styles.statusRow}>
              {sessionCost && sessionCost.calls > 0 ? (
                <Pressable
                  onPress={() => setCostOpen(true)}
                  hitSlop={6}
                  accessibilityRole="button"
                  accessibilityLabel="查看本轮会话费用"
                  style={({ pressed }) => [styles.costPill, { backgroundColor: pressed ? c.hover : c.sidebar }]}
                >
                  <Text style={{ color: c.muted, fontSize: 11 }}>
                    {sessionCost.unpriced?.length ? `~${money(sessionCost.cost_usd)}` : money(sessionCost.cost_usd)}
                  </Text>
                </Pressable>
              ) : null}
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
        ) : null}
        {liveTurn ? <LiveProgress turn={liveTurn} /> : null}
      </View>

      <KeyboardAvoidingView
        style={{ flex: 1 }}
        behavior={Platform.OS === 'ios' ? 'padding' : undefined}
      >
        <View style={{ flex: 1 }}>
          {/* Until the chosen view's cache hydrates, the transcript below is
              still the previous view's; show a placeholder rather than stale
              turns. */}
          {hydratedView !== view || (loading && !transcript) ? (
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
            <FileLinkContext.Provider value={fileLinks}>
            <ResultMediaContext.Provider value={authorizedResults ? resultMedia : null}>
            <FlatList
              ref={listRef}
              data={turns}
              onViewableItemsChanged={onVisible}
              keyExtractor={(item) => item.key}
              renderItem={({ item }) => <TurnRow turn={item} result={item.id ? turnResults.get(item.id) : undefined} />}
              ListHeaderComponent={
                olderBusy || error ? (
                  <View>
                    {olderBusy ? (
                      <ActivityIndicator size="small" color={c.muted} style={{ marginBottom: 8 }} />
                    ) : null}
                    {error ? (
                      <Text style={[styles.banner, { color: c.danger, backgroundColor: c.sidebar }]}>
                        {error}
                      </Text>
                    ) : null}
                  </View>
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
                if (distance < 80) setNewAt(null)
                // Near the top, read the page above.
                if (contentOffset.y < 160) void loadOlder()
              }}
              scrollEventThrottle={100}
            />
            </ResultMediaContext.Provider>
            </FileLinkContext.Provider>
          )}

          {showJump ? (
            <Pressable
              onPress={jumpToLatest}
              style={[styles.jump, { backgroundColor: c.accent }]}
              accessibilityRole="button"
              accessibilityLabel={newBelow ? '有新消息，回到最新' : '回到最新'}
            >
              {newBelow ? (
                <View style={[styles.newDot, { backgroundColor: c.accentText }]} />
              ) : (
                <ArrowDown size={13} color={c.accentText} strokeWidth={2} />
              )}
              <Text style={{ color: c.accentText, fontSize: 12 }}>
                {newBelow ? '新消息' : '回到最新'}
              </Text>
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
            status={stopping ? '正在停止…' : reconnecting && !connected ? '实时连接重试中…' : running ? '正在执行' : undefined}
            stopping={stopping}
            onStop={managed && running ? () => {
              if (runningTurnID) void command('cancel', runningTurnID)
              else setSendError('正在同步当前回合，请稍后再试')
            } : undefined}
            modelLabel={models.length ? `模型 ${modelLabel}` : undefined}
            effortLabel={efforts.length ? `思考 ${effortLabel(effortText || '默认')}` : undefined}
            canFast={canFast}
            fastActive={serviceTier === 'priority'}
            inheritsSpeed={serviceTier === ''}
            onToggleFast={toggleFast}
            onPickModel={() => setPicker('model')}
            onPickEffort={() => setPicker('effort')}
            onSend={send}
          />
        )}
        {managed && running && transcript && <AgentActions events={transcript.events}
          gateway={gateway} token={token} session={ref} />}
      </KeyboardAvoidingView>

      <FilePreview
        visible={fileTarget !== null}
        gateway={gateway}
        token={token}
        session={ref}
        target={fileTarget}
        onClose={() => setFileTarget(null)}
      />

      <Sheet visible={menuOpen} onClose={() => setMenuOpen(false)} title={heading}>
        <ScrollView style={{ maxHeight: 520 }} contentContainerStyle={{ paddingBottom: 4 }}>
        <SheetSection>
          {!readOnly && session ? (
            <MenuRow
              label="重命名会话"
              detail="只改这台手机上的显示名"
              icon={<Pencil size={16} color={c.text} strokeWidth={1.7} />}
              onPress={() => {
                setMenuOpen(false)
                setRenameText(heading)
                setRenameOpen(true)
              }}
            />
          ) : null}
          <MenuRow
            label="用量与费用"
            detail={sessionCost ? `${sessionCost.calls} 次调用 · 缓存命中 ${cacheHit(sessionCost.cache_hit)}` : '还没有用量'}
            icon={<Wallet size={16} color={c.text} strokeWidth={1.7} />}
            onPress={() => {
              setMenuOpen(false)
              setCostOpen(true)
            }}
          />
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
        </ScrollView>
      </Sheet>

      {terminalOpen && token && <RemoteTerminal gateway={gateway} token={token} session={ref} onClose={closeTerminal} />}

      <Sheet visible={renameOpen} onClose={() => setRenameOpen(false)} title="重命名会话">
        <ScrollView
          style={{ flexShrink: 1 }}
          contentContainerStyle={{ paddingHorizontal: 16, gap: 12 }}
          keyboardShouldPersistTaps="handled"
        >
          <TextInput
            value={renameText}
            onChangeText={setRenameText}
            placeholder="会话标题"
            placeholderTextColor={c.muted}
            autoFocus
            returnKeyType="done"
            onSubmitEditing={() => void saveTitle(renameText)}
            style={{
              color: c.text, backgroundColor: c.sidebar, borderColor: c.border,
              borderWidth: StyleSheet.hairlineWidth, borderRadius: 10,
              paddingHorizontal: 12, paddingVertical: 11, fontSize: 15,
            }}
          />
          <Pressable
            onPress={() => void saveTitle(renameText)}
            style={({ pressed }) => ({
              backgroundColor: c.accent, borderRadius: 10, paddingVertical: 12,
              alignItems: 'center', opacity: pressed ? 0.82 : 1,
            })}
          >
            <Text style={{ color: c.accentText, fontSize: 15, fontWeight: '600' }}>保存</Text>
          </Pressable>
          {override ? (
            <Pressable onPress={() => void saveTitle('')} style={{ alignItems: 'center', paddingVertical: 6 }}>
              <Text style={{ color: c.muted, fontSize: 13 }}>恢复原标题</Text>
            </Pressable>
          ) : null}
        </ScrollView>
      </Sheet>

      <Sheet visible={costOpen} onClose={() => setCostOpen(false)} title="用量与费用">
        <ScrollView style={{ maxHeight: 480 }} contentContainerStyle={{ paddingBottom: 4 }}>
          <SheetSection>
            <View style={{ paddingHorizontal: 10, paddingVertical: 10, gap: 10 }}>
              {sessionCost && sessionCost.calls > 0 ? (
                <>
                  <View style={{ flexDirection: 'row', alignItems: 'baseline', gap: 8 }}>
                    <Text style={{ color: c.text, fontSize: 26, fontWeight: '700' }}>
                      {sessionCost.unpriced?.length ? `~${money(sessionCost.cost_usd)}` : money(sessionCost.cost_usd)}
                    </Text>
                    <Text style={{ color: c.muted, fontSize: 12 }}>{sessionCost.calls} 次调用</Text>
                  </View>
                  <View style={{ gap: 6 }}>
                    <CostLine label="输入" value={tokenCount(sessionCost.input)} />
                    <CostLine label="输出" value={tokenCount(sessionCost.output)} />
                    <CostLine label="缓存读" value={tokenCount(sessionCost.cache_read)} />
                    <CostLine label="缓存写" value={tokenCount(sessionCost.cache_write)} />
                    <CostLine label="缓存命中" value={cacheHit(sessionCost.cache_hit)} />
                  </View>
                  {sessionCost.models.length ? (
                    <View style={{ gap: 6, marginTop: 2 }}>
                      <Text style={{ color: c.muted, fontSize: 11 }}>按模型</Text>
                      {sessionCost.models.map((model) => (
                        <View key={model.model} style={{ flexDirection: 'row', gap: 8 }}>
                          <Text style={{ color: c.text, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                            {model.model}
                          </Text>
                          <Text style={{ color: c.muted, fontSize: 11 }}>
                            {model.calls} 次 · {model.priced ? money(model.cost_usd) : '未定价'}
                          </Text>
                        </View>
                      ))}
                    </View>
                  ) : null}
                  {sessionCost.unpriced?.length ? (
                    <Text style={{ color: c.warning, fontSize: 11, lineHeight: 16 }}>
                      价格表未收录 {sessionCost.unpriced.join('、')}，合计是下限。
                    </Text>
                  ) : null}
                </>
              ) : (
                <Text style={{ color: c.muted, fontSize: 13 }}>这段对话还没有可计价的用量。</Text>
              )}
            </View>
          </SheetSection>
        </ScrollView>
      </Sheet>

      <ModelEffortSheets picker={picker} models={modelOptions} efforts={effortOptions}
        model={selectedModel} effort={effortText} onModel={chooseModel} onClose={() => setPicker(null)}
        onEffort={level => { setEffortPick({ session: sessionKey, value: level }); setPicker(null) }} />
      {originalImage && <OriginalImageModal connection={resultConnection} target={originalImage.target} gallery={originalImage.gallery} onClose={() => setOriginalImage(undefined)} />}
    </View>
  )
}

// LiveProgress is the running turn's state in the fixed header, where it stays
// visible however far the transcript is scrolled. The inline trace says the
// same thing; this is the line a user can find without hunting.
function LiveProgress({ turn }: { turn: Turn }) {
  const { c } = useTheme()
  const [, setTick] = useState(0)
  useEffect(() => {
    const timer = setInterval(() => setTick((value) => value + 1), 1000)
    return () => clearInterval(timer)
  }, [])
  const elapsed = elapsedLabel(turn.started, turn.finished, true)
  let tool = ''
  for (let i = turn.blocks.length - 1; i >= 0; i--) {
    const block = turn.blocks[i]
    if (block.kind === 'tool' && block.tool?.status === 'pending') {
      const value = block.tool
      tool = [value.summary, value.command, value.path, value.pattern, value.name]
        .find((item) => item?.trim()) ?? ''
      break
    }
  }
  return (
    <View style={[styles.liveBar, { backgroundColor: c.sidebar, borderTopColor: c.border }]}>
      <ActivityIndicator size="small" color={c.warning} />
      <Text style={[styles.liveText, { color: c.muted }]} numberOfLines={1}>
        正在执行{elapsed ? ` · ${elapsed}` : ''}{tool ? ` · ${oneLine(tool, 48)}` : ''}
      </Text>
    </View>
  )
}

function CostLine({ label, value }: { label: string; value: string }) {
  const { c } = useTheme()
  return (
    <View style={{ flexDirection: 'row', alignItems: 'center' }}>
      <Text style={{ color: c.muted, fontSize: 12.5, flex: 1 }}>{label}</Text>
      <Text style={{ color: c.text, fontSize: 12.5 }}>{value}</Text>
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
  titleButton: {
    flex: 1,
    minWidth: 0,
    minHeight: 36,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 2,
    borderRadius: 8,
  },
  h1: {
    flex: 1,
    minWidth: 0,
    fontSize: 16,
    lineHeight: 21,
    fontWeight: '600',
  },
  statusChip: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    maxWidth: 110,
    paddingHorizontal: 4,
  },
  sub: {
    fontSize: 11,
    lineHeight: 15,
    paddingHorizontal: 16,
  },
  details: {
    paddingTop: 6,
    gap: 2,
  },
  statusRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 16,
    paddingTop: 4,
  },
  statusText: {
    fontSize: 12,
  },
  sync: {
    fontSize: 12,
  },
  cwd: {
    flex: 1,
    fontSize: 11,
  },
  costPill: {
    borderRadius: 9,
    paddingHorizontal: 7,
    paddingVertical: 3,
  },
  liveBar: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 16,
    paddingVertical: 5,
  },
  liveText: {
    flex: 1,
    fontSize: 11.5,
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
    fontSize: 12,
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
  newDot: {
    width: 7,
    height: 7,
    borderRadius: 3.5,
  },
})
