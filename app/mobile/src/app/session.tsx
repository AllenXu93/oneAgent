import { conversationEvents } from '../../../../shared/conversation-summary.ts'
import { useSummaryHistory } from '@/lib/useSummaryHistory'
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import {
  ActivityIndicator,
  Alert,
  FlatList,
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
import { AgentActions, pendingActions } from '@/components/AgentActions'
import { completionKey, completionOnly, completionTarget, visibleTurns } from '@/lib/completions'
import { ConversationPager } from '@/components/ConversationPager'
import { useConversationPager } from '@/lib/useConversationPager'
import { KeyboardInset } from '@/components/KeyboardInset'
import { Composer } from '@/components/Composer'
import { useQueueSync } from '@/lib/queueSync'
import { MessageQueue } from '@/components/MessageQueue'
import { ModelEffortSheets, type ModelPicker } from '@/components/ModelEffortSheets'
import { ResultMediaContext, type PictureTarget } from '@/components/ResultMedia'
import { OriginalImageModal } from '@/components/TurnResults'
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
  type SendResult,
  type Transcript,
  type TranscriptEvent,
  type TranscriptView,
} from '@/lib/api'
import { clearOpening, hasOpeningPrompt, openingMessage } from '@/lib/startingSession'
import { alternateDrafts, composerDraft, queuedDrafts, queuedKey, restoreComposer } from '@/lib/composerDrafts'
import { cancelTarget, incompatibleSetting } from '@/lib/sessionControls'
import { useAuth } from '@/lib/auth'
import { deleteCache, historyKey, readCache, saveConversation, writeCache, type CachedConversation } from '@/lib/cache'
import { notificationScope } from '@/lib/completionDevice'
import { SessionLinks } from '@/components/SessionLinks'
import { FileLinkContext } from '@/lib/fileLinkContext'
import type { FileTarget } from '@/lib/fileLinks'
import { UsageReport } from '@/components/UsagePanel'
import { hapticError, hapticSuccess } from '@/lib/haptics'
import {
  effortLabel,
  isLive,
  sessionPrice,
  sessionLocation,
  shortPath,
  interactionLabel,
  statusLabel,
  statusTone,
  title,
} from '@/lib/format'
import { useConversationStream } from '@/lib/gatewayStream'
import { awaitingNextTurn, dropStarted, settleEchoes, type Echo, type Queued } from '@/lib/echoes'
import type { DraftImage } from '@/lib/imageDrafts'
import { prepareSend, type PendingSend } from '@/lib/pendingSend'
import { PendingDelivery, usePendingDelivery } from '@/components/PendingDelivery'
import { mergeResults, purgeResults, saveResult } from '@/lib/resultCache'
import { useAppForeground, useSingleFlight } from '@/lib/polling'
import type { TurnResult, TurnResultUpdate } from '@/lib/results'
import { loadSessionSpeed, saveSessionSpeed, supportsFast, type SessionSpeed } from '@/lib/session-speed'
import { useTheme } from '@/lib/theme'
import { forgetLocalTitle, loadTitles } from '@/lib/titles'
import { watchWindow } from '../../../../shared/session-wire.ts'
import { applyTranscript, needsWindowReload, reconcileHistoryWindow, type ConversationRead, type OlderHistory } from '@/lib/transcript'
import { buildTurns, elapsedLabel, isLiveStatus, needsOlderMessages, oneLine, projectActiveDrafts, type Turn } from '@/lib/turns'
import { markRead } from '@/lib/unread'

const conversationPageSize = 200
const requireFreshRead = (mode: ConversationRead) => mode === 'action' || mode === 'silent'
const turnViewability = { viewAreaCoveragePercentThreshold: 1 }

type ConversationItem = Turn | { key: string; readThrough: string }

function throughOf(events: TranscriptEvent[]): string {
  let at = 0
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

function leaveConversation() {
  if (router.canGoBack()) router.back()
  else router.replace('/')
}

function ConversationScreen({ scope }: { scope: string }) {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { token, gateway, signOut, isCurrentConnection } = useAuth()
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

  const [transcript, setTranscript] = useState<Transcript | null>(null)
  const [opening, setOpening] = useState(() => openingMessage(isCurrentConnection, ref))
  useLayoutEffect(() => {
    if (opening) clearOpening(isCurrentConnection, opening)
  }, [isCurrentConnection, opening])
  if (opening && hasOpeningPrompt(transcript)) setOpening(undefined)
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
  useEffect(() => {
    if (!notice) return
    const timer = setTimeout(() => setNotice(''), 2400)
    return () => clearTimeout(timer)
  }, [notice])
  const [sending, setSending] = useState(false)
  const [stopping, setStopping] = useState(false)
  const stoppingNow = useRef(false)
  const [panel, setPanel] = useState<'menu' | 'rename' | 'cost' | 'terminal' | null>(null)
  const closePanel = useCallback(() => setPanel(null), [])
  // The compact header identifies the target. Model, path and view switch live
  // in this disclosure, reopened only when the user wants them.
  const [detailsOpen, setDetailsOpen] = useState(false)
  // The session a message arrived in while the user was reading further up,
  // so the jump button can say there is something new. Keying it by session
  // hides the hint on a route change without an effect writing state.
  const [newAt, setNewAt] = useState<string | null>(null)
  const [machineInfo, setMachineInfo] = useState<MachineInfo | null>(null)
  const [sessionModel, setSessionModel] = useState('')
  const [sessionEffort, setSessionEffort] = useState('')
  const [titles, setTitles] = useState<Record<string, string>>({})
  const [renameText, setRenameText] = useState('')
  // The price belongs to one session; storing its key keeps a slow answer for
  // the previous conversation from showing under the new one's header.
  const [cost, setCost] = useState<{ key: string; value: SessionCost | null } | null>(null)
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
  const [picker, setPicker] = useState<ModelPicker>(null)

  const transcriptRevision = useRef(0)
  const accessEpoch = useRef(0)
  const [composerVersion, setComposerVersion] = useState(0)
  const sessionKey = refOf(ref)
  const [alternates, setAlternates] = useState(() => alternateDrafts.read(isCurrentConnection, sessionKey) ?? [])
  const unsent = alternates[0]
  const sendingNow = useRef(false)
  const listRef = useRef<FlatList<ConversationItem>>(null)
  const [olderHistory, setOlderHistory] = useState<OlderHistory>({ events: [], before: 0 })
  const olderRef = useRef(olderHistory)
  const olderRequest = useRef<AbortController | null>(null)
  const invalidHistoryCursor = useRef(false)
  const [olderBusy, setOlderBusy] = useState(false)
  const [olderError, setOlderError] = useState('')
  const replaceOlder = useCallback((next: OlderHistory) => {
    olderRef.current = next
    setOlderHistory(next)
  }, [])
  const cancelOlder = useCallback(() => {
    olderRequest.current?.abort()
    olderRequest.current = null
    setOlderBusy(false)
  }, [])
  const resetOlder = useCallback((before: number) => {
    cancelOlder()
    setOlderError('')
    replaceOlder({ events: [], before })
  }, [cancelOlder, replaceOlder])
  const reconcileOlder = useCallback((previous: Transcript | null, next: Transcript) => {
    const older = olderRef.current
    if (invalidHistoryCursor.current) {
      invalidHistoryCursor.current = false
      if (previous?.previous_cursor !== next.previous_cursor) setOlderError('')
      cancelOlder()
      replaceOlder({ events: [], before: next.previous_cursor ?? 0 })
      return
    }
    const result = reconcileHistoryWindow(previous, next, older)
    if (result === older) return
    if (older.before !== result.before || older.events.length > result.events.length || !result.events.length) {
      cancelOlder()
      setOlderError('')
    }
    replaceOlder(result)
  }, [cancelOlder, replaceOlder])
  // Both dragging and paging pause automatic following while reading history.
  const atBottom = useRef(true)
  const userMoved = useRef(false)
  // switched says the last message asked for another model or effort, so the
  // row the gateway answers with may not have it yet.
  const switched = useRef(false)

  const newBelow = newAt === sessionKey
  const modelChoice = modelPick.session === sessionKey ? modelPick.value : ''
  const effortChoice = effortPick.session === sessionKey ? effortPick.value : ''
  // What a reconnect resumes from, and the view the socket is subscribed to.
  const currentView = useRef<TranscriptView>(view)
  const [watchReady, setWatchReady] = useState(false)
  // The latest transcript and row, for the socket handler: a push may land
  // between renders, and the echo/read decisions need the merged result.
  const transcriptRef = useRef<Transcript | null>(null)
  const sessionRef = useRef<Session | null>(null)
  useLayoutEffect(() => {
    let active = true
    currentView.current = view
    transcriptRevision.current++
    invalidHistoryCursor.current = false
    olderRequest.current?.abort()
    olderRequest.current = null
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
      setLoading(!cached)
      setHydratedView(view)
    })
    return () => { active = false }
  }, [scope, sessionKey, view, resetOlder])

  const dropCachedHistory = useCallback(() => {
    accessEpoch.current++
    transcriptRevision.current++
    for (const choice of ['default', 'chat', 'full'] as const) {
      deleteCache(scope, 'history', historyKey(sessionKey, choice))
    }
    transcriptRef.current = null
    resetOlder(0)
    setWatchReady(false)
    purgeResults(scope, sessionKey)
    setOpening(undefined)
    alternateDrafts.write(isCurrentConnection, sessionKey)
    setAlternates([])
    setAuthorizedResults(false)
    sessionRef.current = null
    setSession(null)
    setDrafts([])
    setFileTarget(null)
    setPanel(null)
    setRenameText('')
    setPicker(null)
    setCost(null)
    setQueued({ session: sessionKey, items: [] })
    setEchoes({ session: sessionKey, items: [] })
    setOriginalImage(undefined)
    setTurnResults(new Map())
    setTranscript(null)
    setLoading(false)
  }, [scope, sessionKey, resetOlder, isCurrentConnection])

  // Only the session in front holds a socket. Leaving it closes the watch, so
  // a stack of visited sessions does not keep waking up.
  const viewport = useRef({ scope, session: sessionKey, turns: new Set<string>() })
  const [visibleReadMarker, setVisibleReadMarker] = useState('')
  const [firstTurn, setFirstTurn] = useState(0)
  const onVisible = useCallback(({ viewableItems }: { viewableItems: { item: ConversationItem; index?: number | null }[] }) => {
    const first = viewableItems.find(({ item }) => !('readThrough' in item))
    if (first?.index != null) setFirstTurn(first.index)
    viewport.current.turns = new Set(viewableItems.flatMap(({ item }) => item.key.startsWith('id:') ? [item.key.slice(3)] : []))
    setVisibleReadMarker(viewableItems.find(({ item }) => 'readThrough' in item)?.item.key ?? '')
  }, [])
  const [focused, setFocused] = useState(false)
  const foreground = useAppForeground()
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
  useLayoutEffect(() => {
    if (focused && foreground) return cancelOlder
  }, [focused, foreground, cancelOlder])

  const pollingKey = JSON.stringify([scope, sessionKey, view])
  const canLoad = focused && foreground && valid && !!token && hydratedView === view
  const loadDetail = useCallback(async (key: string, signal: AbortSignal) => {
    try {
      return await api.turn(gateway, token, ref, key, signal)
    } catch (caught) {
      if (!signal.aborted && isCurrentConnection() && caught instanceof ApiError) {
        if (caught.status === 401) void signOut()
        if (caught.status === 403) {
          dropCachedHistory()
          setError(errorMessage(caught))
        }
      }
      throw caught
    }
  }, [gateway, token, ref, isCurrentConnection, signOut, dropCachedHistory])
  const applyResults = useCallback((updates: TurnResultUpdate[]) => {
    for (const update of updates) saveResult(scope, sessionKey, update.turn_id, update.result)
    setTurnResults(current => mergeResults(current, updates))
  }, [scope, sessionKey])
  const summaryDenied = useCallback((caught: ApiError) => {
    if (!isCurrentConnection()) return
    if (caught.status === 401) void signOut()
    else {
      dropCachedHistory()
      setError(errorMessage(caught))
    }
  }, [isCurrentConnection, signOut, dropCachedHistory])
  const summary = useSummaryHistory({
    enabled: canLoad && view === 'default', authorized: authorizedResults, gateway, token, ref,
    settledCursor: isLiveStatus(transcript?.status) ? undefined : transcript?.next_cursor,
    onResults: applyResults, onDenied: summaryDenied,
  })
  const history = view === 'default' && authorizedResults ? summary.history : undefined
  const awaitingSummary = view === 'default' && authorizedResults && summary.pending
  const refreshSummary = summary.refresh
  const hasOlder = history ? !!history.before : !awaitingSummary && olderHistory.before > 0

  // Watch the focused conversation on the app's existing gateway connection.
  const { send: streamSend, connected, row: feedRow } = useConversationStream(sessionKey, focused && foreground && valid && authorizedResults && hydratedView === view, {
    onMessage: (message) => {
      if (!isCurrentConnection() || message.session !== sessionKey || hydratedView !== view || (message.view && message.view !== view)) return
      if (message.type === 'turn_results' && message.results?.length) {
        applyResults(message.results)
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
        setWatchReady(true)
        if (message.reset) setDrafts([])
        const previous = transcriptRef.current
        const next = applyTranscript(previous, message)
        if (next && next !== previous) {
          transcriptRevision.current++
          if (message.reset || !previous) reconcileOlder(previous, next)
          if (history && previous?.next_cursor === next.next_cursor &&
            (message.reset || ((isLiveStatus(previous.status) || message.updates?.length) && !isLiveStatus(next.status)))) void refreshSummary()
          setAuthorizedResults(true)
          transcriptRef.current = next
          setTranscript(next)
          // A reset is a view change, not a new turn; only real growth while
          // the reader is scrolled away earns the "new messages" hint.
          if (!message.reset && userMoved.current && !atBottom.current && next.events.length > (previous?.events.length ?? 0)) {
            setNewAt(sessionKey)
          }
          saveConversation(scope, sessionKey, view, { row: sessionRef.current ?? undefined, transcript: next })
          setLoading(false)
          // The real message replaces its echo, and a queued message whose
          // turn has started stops waiting.
          setEchoes((current) => settleEchoes(current, sessionKey, next.events))
          setQueued((current) => dropStarted(current, sessionKey, next.events))
        }
        setError('')
      } else if (message.type === 'error') {
        setWatchReady(false)
        setError(message.message || '同步失败')
        if (message.status_code === 401) void signOut()
        if (message.status_code === 403 || message.status_code === 404) dropCachedHistory()
      }
    },
    onOpen: (send) => {
      setWatchReady(false)
      setDrafts([])
      // The gateway knows "chat", "full" and empty; the default view is empty.
      send({
        op: 'watch', deltas: true,
        session: sessionKey,
        view: view === 'default' ? undefined : view,
        // Reuse only the exact cached window. An offline edit, reorder or
        // expired cursor makes the gateway reset the projection.
        ...watchWindow(transcriptRef.current),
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

  const resultConnection = useMemo(() => ({ gateway, token, scope, session: ref, online: connected, turnResults }), [gateway, token, scope, ref, connected, turnResults])
  const resultMedia = useMemo(() => ({
    connection: resultConnection,
    openImage: (target: PictureTarget, gallery?: PictureTarget[]) => setOriginalImage({ target, gallery }),
  }), [resultConnection])

  const load = useSingleFlight(pollingKey, canLoad, async (signal, mode: ConversationRead) => {
    const mine = transcriptRevision.current
    const access = accessEpoch.current
    const current = () => !signal.aborted && isCurrentConnection() && currentView.current === view && access === accessEpoch.current
    if (mode === 'initial' && !transcriptRef.current) setLoading(true)
    try {
      const readWindow = await needsWindowReload(mode, connected && watchReady && authorizedResults,
        transcriptRef.current, () => api.events(gateway, token, ref, 'chat', 1, {}, signal))
      if (!current() || (mode === 'verify' && mine !== transcriptRevision.current)) return
      if (mode === 'verify' && !readWindow && !error) return
      const [rowReply, windowReply] = await Promise.allSettled([
        api.get(gateway, token, ref, signal),
        readWindow ? api.events(gateway, token, ref, view, conversationPageSize, {}, signal) : undefined,
      ])
      if (!current()) return
      // A transient row failure must not hide a concurrent access revocation.
      const denied = [rowReply, windowReply].find(reply => reply.status === 'rejected' &&
        reply.reason instanceof ApiError && [401, 403, 404].includes(reply.reason.status))
      if (denied?.status === 'rejected') throw denied.reason
      if (rowReply.status === 'rejected') throw rowReply.reason
      if (windowReply.status === 'rejected') throw windowReply.reason
      const row = rowReply.value
      const next = windowReply.value
      setAuthorizedResults(true)
      sessionRef.current = row
      setSession(row)
      if (!switched.current) {
        setSessionModel(row.model ?? '')
        setSessionEffort(row.effort ?? '')
      }
      switched.current = false
      // A push during this request may already have newer stream state.
      if (next && mine === transcriptRevision.current) {
        const previous = transcriptRef.current
        reconcileOlder(previous, next)
        transcriptRef.current = next
        setTranscript(next)
        if (previous && next.next_cursor > previous.next_cursor && userMoved.current && !atBottom.current) {
          setNewAt(sessionKey)
        }
        setEchoes((old) => settleEchoes(old, sessionKey, next.events))
        setQueued((old) => dropStarted(old, sessionKey, next.events))
        setWatchReady(false)
        streamSend({
          op: 'watch', deltas: true, session: sessionKey, view: view === 'default' ? undefined : view,
          tail: conversationPageSize, checkpoint: true, reset: true,
        })
      }
      if (transcriptRef.current) saveConversation(scope, sessionKey, view, { row, transcript: transcriptRef.current })
      setError('')
    } catch (caught) {
      if (!current()) return
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      if (caught instanceof ApiError && (caught.status === 403 || caught.status === 404)) dropCachedHistory()
      if (mine === transcriptRevision.current || !transcriptRef.current) setError(errorMessage(caught))
    } finally {
      if (current()) setLoading(false)
    }
  }, requireFreshRead)

  const refresh = useCallback(async () => {
    setRefreshing(true)
    try {
      await Promise.all([load('silent'), refreshSummary()])
    } finally {
      setRefreshing(false)
    }
  }, [load, refreshSummary])

  const loadOlder = useCallback(async (automatic = false) => {
    let before = olderRef.current.before
    if (!canLoad || !isCurrentConnection() || !before || olderRequest.current) return
    const request = new AbortController()
    olderRequest.current = request
    setOlderBusy(true)
    setOlderError('')
    try {
      // A 200-event page can consist entirely of events hidden by this view.
      let page: Transcript
      const requested = new Set<number>()
      do {
        requested.add(before)
        page = await api.events(gateway, token, ref, view, conversationPageSize, { before }, request.signal)
        if (request.signal.aborted || !isCurrentConnection() || currentView.current !== view) return
        if ((page.previous_cursor && requested.has(page.previous_cursor)) || page.next_cursor === before ||
          (page.events.length && !page.events[0].position && page.next_cursor > before)) {
          throw new Error('更早消息的分页位置无效')
        }
        before = page.previous_cursor ?? 0
      } while (!automatic && page.events.length === 0 && before > 0)
      const older = olderRef.current
      replaceOlder({ events: [...page.events, ...older.events], before, pages: (older.pages ?? 0) + requested.size })
      if (page.result_summaries?.length) applyResults(page.result_summaries)
    } catch (caught) {
      if (request.signal.aborted || !isCurrentConnection()) return
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      if (caught instanceof ApiError && caught.status === 409) {
        invalidHistoryCursor.current = true
        void load('silent')
      }
      if (caught instanceof ApiError && (caught.status === 403 || caught.status === 404)) {
        dropCachedHistory()
        setError(errorMessage(caught))
      } else {
        setOlderError(errorMessage(caught))
      }
    } finally {
      if (olderRequest.current === request) {
        olderRequest.current = null
        setOlderBusy(false)
      }
    }
  }, [canLoad, token, gateway, ref, view, isCurrentConnection, signOut, applyResults, load, dropCachedHistory, replaceOlder])

  useEffect(() => {
    if (!canLoad) return
    // Give the watch a chance to resume. The socket opening alone does not
    // guarantee a first transcript, even when a cached window is available.
    const timer = setTimeout(() => void load('initial'), 750)
    return () => clearTimeout(timer)
  }, [canLoad, pollingKey, load, connected])

  // The list and transcript travel independently. Give the watch a short
  // head start, then verify a changed row if its transcript never followed.
  const rowUpdated = feedRow?.updated_at
  const rowStatus = feedRow?.status
  useEffect(() => {
    // A probe must not join and suppress the initial session metadata read.
    if (!canLoad || !rowUpdated || !watchReady || !connected || !sessionRef.current) return
    const revision = transcriptRevision.current
    const timer = setTimeout(() => {
      if (revision === transcriptRevision.current) void load('verify')
    }, 600)
    return () => clearTimeout(timer)
  }, [canLoad, rowUpdated, rowStatus, watchReady, connected, load])

  const waitingForReply = !!opening || isLiveStatus(transcript?.status) || echoes.items.some(echo => echo.accepted)
  useEffect(() => {
    if (!canLoad) return
    const ready = connected && watchReady
    const interval = waitingForReply ? 5_000 : ready ? 30_000 : 15_000
    const tick = setInterval(() => void load('verify'), interval)
    return () => clearInterval(tick)
  }, [canLoad, connected, watchReady, waitingForReply, load, transcript])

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
    void loadTitles(scope).then((saved) => {
      if (live) setTitles(saved)
    })
    return () => { live = false }
  }, [scope, sessionKey])

  const canLoadCost = authorizedResults && focused && foreground && valid && !!token
  const costRevision = useRef(0)
  const loadCost = useSingleFlight(JSON.stringify([scope, sessionKey]), canLoadCost, async signal => {
    // An older gateway has no priced endpoint; the conversation still works
    // and the header simply carries no estimate.
    try {
      for (;;) {
        const revision = costRevision.current
        const value = await api.sessionCost(gateway, token, ref, signal)
        if (signal.aborted) return
        setCost({ key: sessionKey, value })
        if (revision === costRevision.current) return
      }
    } catch (error) {
      if (!signal.aborted && error instanceof ApiError && [403, 404, 501].includes(error.status)) {
        setCost({ key: sessionKey, value: null })
      }
    }
  })

  // The watched transcript owns the turn state once it arrives.
  const sessionStatus = session?.status
  const liveStatus = transcript?.status || sessionStatus || ''
  const requests = useMemo(() => pendingActions(transcript?.events ?? []), [transcript?.events])
  const live = { status: liveStatus, incomplete_reason: requests.reason ?? session?.incomplete_reason }
  const tone = statusTone(live)

  // Draft snapshots reuse the indexed formal history when the active turn is known.
  const formal = useMemo(() => {
    const events: TranscriptEvent[] = history
      ? conversationEvents(history, transcript?.events ?? [], transcript?.next_cursor ?? 0, isLiveStatus(liveStatus))
      : [...olderHistory.events, ...(transcript?.events ?? [])]
    const completed = new Set(events.flatMap(event => event.stream_id ? [event.stream_id] : []))
    // Pending calls are the calls whose result is not on this page; a call
    // that is already an event is that same call, not a second one.
    const shown = new Set(events.map((event) => event.call_id).filter(Boolean))
    const pending = (transcript?.pending ?? []).filter(call => !call.call_id || !shown.has(call.call_id))
    return { completed, events, pending, turns: buildTurns([...events, ...pending], liveStatus) }
  }, [history, olderHistory.events, transcript?.events, transcript?.next_cursor, transcript?.pending, liveStatus])

  const fillingHistory = useMemo(() => !history && !awaitingSummary && !!transcript && !olderError && needsOlderMessages(formal.turns, olderHistory),
    [history, awaitingSummary, transcript, olderError, formal.turns, olderHistory])
  useEffect(() => {
    if (fillingHistory) void loadOlder(true)
  }, [fillingHistory, olderHistory, loadOlder])

  const observedTurns = useMemo(() => {
    if (!connected || !focused || !drafts.length) return formal.turns
    const activeDrafts: TranscriptEvent[] = []
    for (const draft of drafts) {
      if (!draft.stream_id || formal.completed.has(draft.stream_id)) continue
      const type = draft.type === 'assistant_delta' ? 'assistant' : draft.type === 'thinking_delta' ? 'thinking' : ''
      if (type) activeDrafts.push({ ...draft, type })
    }
    if (!activeDrafts.length) return formal.turns
    const projected = !formal.pending.length && projectActiveDrafts(formal.turns, activeDrafts, liveStatus)
    if (projected) return projected
    const calls = new Set(activeDrafts.map(draft => draft.call_id).filter(Boolean))
    const pending = formal.pending.filter(call => !call.call_id || !calls.has(call.call_id))
    return buildTurns([...formal.events, ...activeDrafts, ...pending], liveStatus)
  }, [formal, drafts, connected, focused, liveStatus])

  const awaitingTurn = awaitingNextTurn(echoes.items, observedTurns.at(-1))
  const turns = useMemo(() => {
    const last = observedTurns.at(-1)
    if (!awaitingTurn || !last?.running) return observedTurns
    return [...observedTurns.slice(0, -1), { ...last, running: false }]
  }, [observedTurns, awaitingTurn])

  // A sent message can fall outside a long turn's live window.
  // Reconcile it against the same events that actually render on screen.
  if (echoes.items.length && (history || olderHistory.events.length)) {
    const settled = settleEchoes(echoes, sessionKey, formal.events)
    if (settled !== echoes) setEchoes(settled)
  }

  // The marker follows the last formal turn. It has to enter the viewport
  // before a new cursor can advance the read mark, including after a push.
  const readThrough = authorizedResults && turns.length && transcript?.events.length
    ? throughOf(transcript.events)
    : ''
  const readMarker = readThrough ? `read:${view}:${transcript?.next_cursor}:${readThrough}` : ''
  const conversationItems = useMemo<ConversationItem[]>(() => (
    readMarker ? [...turns, { key: readMarker, readThrough }] : turns
  ), [turns, readMarker, readThrough])
  useEffect(() => {
    if (canLoad && visibleTurns.current === viewport.current && readMarker && readMarker === visibleReadMarker) {
      void markRead(sessionKey, readThrough, scope, { gateway, token, ref })
    }
  }, [canLoad, gateway, readMarker, readThrough, ref, scope, sessionKey, token, visibleReadMarker])

  const liveCost = isLiveStatus(liveStatus)
  useEffect(() => {
    if (!canLoadCost) return
    costRevision.current++
    void loadCost()
    if (!liveCost) return
    // A running turn spends as it works; a slow poll keeps the header honest
    // without fetching for every streamed delta.
    const timer = setInterval(loadCost, 15000)
    return () => clearInterval(timer)
  }, [canLoadCost, liveCost, loadCost])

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
  const modelLabel = selectedModel
    ? (models.find((model) => model.id === selectedModel)?.name || selectedModel)
    : '默认'
  const requestedEffort = effortChoice || sessionEffort
  const incompatibleEffort = incompatibleSetting(requestedEffort, efforts)
  const effortText = incompatibleEffort ? '' : requestedEffort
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
  }

  const canSteerImages = machineInfo?.clis?.find(item => item.cli === ref.engine)?.capabilities?.steer_images ?? ['codex', 'claude'].includes(ref.engine)
  function steerCapable(changed: boolean): boolean {
    if (changed) return false
    const mode = machineInfo?.clis?.find((item) => item.cli === ref.engine)?.capabilities?.steer
    // An engine that only queues input runs the message as its next turn.
    return mode !== 'queued' && mode !== 'none'
  }

  function dropQueued(turnID: string) {
    queuedDrafts.write(isCurrentConnection, queuedKey(sessionKey, turnID))
    setQueued((current) =>
      current.session === sessionKey
        ? { session: sessionKey, items: current.items.filter((item) => item.turnID !== turnID) }
        : current,
    )
  }

  function restoreDraft(draft: ReturnType<typeof composerDraft>, rotate = false) {
    setAlternates(restoreComposer(isCurrentConnection, sessionKey, draft, alternates, rotate))
    setComposerVersion(value => value + 1)
  }

  function failed(message: string, attempt?: PendingSend) {
    if (!isCurrentConnection()) return
    if (attempt?.kind !== 'send') return setSendError(message)
    const draft = { text: attempt.text, images: attempt.images }
    const current = composerDraft(isCurrentConnection, sessionKey)
    // A late rejection must not overwrite the next message being composed.
    if (current.text || current.images.length) {
      const next = [...alternates, draft]
      alternateDrafts.write(isCurrentConnection, sessionKey, next)
      setAlternates(next)
      setSendError(message + ' 可切换草稿查看原消息。')
    } else {
      restoreDraft(draft)
      setSendError(message + ' 原消息已放回输入框。')
    }
  }

  function confirmed(attempt: Extract<PendingSend, { kind: 'send' }>, result: SendResult) {
    const { id, text, images, options } = attempt
    const turnID = result.turn_id
    const events = transcriptRef.current?.events ?? []
    setSendError('')
    setModelPick({ session: sessionKey, value: '' })
    setEffortPick({ session: sessionKey, value: '' })
    if (result.mode === 'queued' && turnID) {
      queuedDrafts.write(isCurrentConnection, queuedKey(sessionKey, turnID), { text, images })
      setEchoes(current => ({ ...current, items: current.items.filter(item => item.id !== id) }))
      const changed = !!options.model || !!options.effort || (images.length > 0 && !canSteerImages)
      setQueued(current => dropStarted({
        session: sessionKey,
        items: [
          ...current.items.filter(item => item.turnID !== turnID),
          { turnID, text, images, steerable: steerCapable(changed) },
        ],
      }, sessionKey, events))
    } else {
      setEchoes(current => {
        // A restored receipt may arrive after the original screen was closed.
        const echo = current.items.find(item => item.id === id) ??
          { id, text, images, at: new Date(attempt.created).toISOString(), after: '' }
        return settleEchoes({
          session: sessionKey,
          items: [...current.items.filter(item => item.id !== id), { ...echo, accepted: true, turnID }],
        }, sessionKey, events)
      })
    }
    void load('action')
  }

  const delivery = usePendingDelivery(scope, ref, (attempt, accepted) => {
    if (attempt.kind === 'send' && accepted.kind === 'send') confirmed(attempt, accepted.result)
  }, failed)
  const recovering = !!(delivery.recovery || delivery.readError)
  const pending = delivery.recovery?.attempt
  const posting = pending?.kind === 'send' || echoes.items.some(echo => !echo.accepted)
  const hasOutgoing = echoes.items.length > 0 || pending?.kind === 'send'

  async function send(text: string, queue: boolean, images: DraftImage[], onDispatch: () => void): Promise<boolean> {
    if (sendingNow.current || delivery.checking || recovering) return false
    if (incompatibleEffort) {
      setSendError('当前模型不支持原思考等级，请在生成设置中重新选择')
      setPicker('settings')
      return false
    }
    if (ref.engine === 'codex' && !speedReady) {
      setSendError('正在读取会话速度配置，请稍后发送')
      return false
    }
    const model = modelChoice && modelChoice !== sessionModel ? modelChoice : undefined
    const effort = effortChoice && effortChoice !== sessionEffort ? effortChoice : undefined
    const tier = serviceTier || undefined
    // Queueing only means something while a turn runs; otherwise the message
    // starts the next turn anyway.
    const useQueue = queue && managed && running
    const attempt = prepareSend({
      kind: 'send', ref, text, options: { queue: useQueue, model, effort, service_tier: tier },
    }, images)
    if (attempt.kind !== 'send') return false
    sendingNow.current = true
    const echo: Echo = {
      id: attempt.id,
      text,
      at: new Date().toISOString(),
      after: throughOf(transcriptRef.current?.events ?? []),
      afterPosition: transcriptRef.current?.events.at(-1)?.position,
      afterTurnID: turns.at(-1)?.id,
      completedKey: running ? undefined : observedTurns.at(-1)?.key,
      images,
    }
    onDispatch()
    pager.onOutgoing()
    setEchoes((current) => ({
      session: sessionKey,
      items: [...(current.session === sessionKey ? current.items : []), echo],
    }))
    setSending(true)
    setSendError('')
    setNotice('')
    try {
      const accepted = await delivery.send(attempt)
      if (accepted?.kind !== 'send') {
        setEchoes(current => ({ ...current, items: current.items.filter(item => item.id !== echo.id) }))
        return false
      }
      // The daemon keeps the switch with the session from here on, so the
      // pickers go back to showing the session's setting. Sending a pick that
      // was already applied would re-pin a model the user chose once.
      setSessionModel(modelChoice || sessionModel)
      setSessionEffort(effortChoice || sessionEffort)
      switched.current = !!model || !!effort
      confirmed(attempt, accepted.result)
      hapticSuccess()
      return true
    } catch (caught) {
      hapticError()
      setEchoes(current => ({ ...current, items: current.items.filter(item => item.id !== echo.id) }))
      failed(errorMessage(caught), attempt)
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
          setNotice('未能插话，消息已排队')
          break
        default:
          setNotice('没有加入当前回合，消息仍在队列')
      }
      void load('action')
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
    } finally {
      setSending(false)
    }
  }

  function takeBackQueued(item: Queued) {
    if (!item.missingImages) return void withdraw(item)
    Alert.alert('本机没有原图', '撤回后只能恢复文字，图片需要重新添加。', [
      { text: '保留排队', style: 'cancel' },
      { text: '仍然撤回', onPress: () => void withdraw(item) },
    ])
  }

  async function withdraw(item: Queued) {
    if (sendingNow.current || !isCurrentConnection()) return
    sendingNow.current = true
    setSending(true)
    setSendError('')
    try {
      await api.removeQueued(gateway, token, ref, item.turnID)
      if (!isCurrentConnection()) return
      if (item.text || item.images.length) restoreDraft({ text: item.text, images: item.images })
      dropQueued(item.turnID)
      void load('action')
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
    } finally {
      sendingNow.current = false
      setSending(false)
    }
  }

  const running = isLive(live)
  const [approvalSaving, setApprovalSaving] = useState(false)
  const { error: queueError, approval, approvalOptions, activeTurn, clearSnapshot } = useQueueSync(gateway, token, ref, session?.managed_id,
    valid && authorizedResults && focused && foreground && !completionOnly(ref), connected, running,
    sending || stopping || delivery.checking || approvalSaving, transcriptRef, setQueued, signOut, isCurrentConnection, detailsOpen)
  const latestID = turns.at(-1)?.id
  // A new receipt can precede the transcript. Never cancel the previous
  // turn, an unrelated live writer or a queued follow-up.
  const receiptID = echoes.items.findLast(item => item.accepted && item.completedKey)?.turnID
  const runningTurnID = awaitingTurn
    ? cancelTarget(running && activeTurn === receiptID && activeTurn !== latestID, activeTurn)
    : cancelTarget(running, latestID) ?? cancelTarget(running, activeTurn)
  const policy: Record<string, string> = { default: '默认策略', native: '由原生 CLI 决定', interactive: '交互审批', bypass: 'Full · 跳过审批', 'no-tools': '禁用工具' }

  function editApproval() {
    const id = session?.managed_id
    if (!id || !approval || !canEditApproval) return
    const expected = approval
    async function save(mode: 'interactive' | 'default') {
      if (!id || !isCurrentConnection()) return
      setApprovalSaving(true)
      try {
        await api.setApproval(gateway, token, ref, id, expected, mode)
      } catch (caught) {
        if (!isCurrentConnection()) return
        if (caught instanceof ApiError && caught.status === 401) void signOut()
        else Alert.alert('未能修改权限', errorMessage(caught))
      } finally {
        clearSnapshot()
        setApprovalSaving(false)
      }
    }
    Alert.alert('会话权限', '仅对本会话后续轮次生效。恢复默认会清除显式设置。开启 Full 请在执行机上操作。', [
      ...(approvalOptions?.includes('default') && approval !== 'default' && approval !== 'native'
        ? [{ text: '恢复默认', onPress: () => void save('default') }] : []),
      ...(approvalOptions?.includes('interactive') && approval !== 'interactive'
        ? [{ text: '交互审批', onPress: () => void save('interactive') }] : []),
      { text: '取消', style: 'cancel' },
    ])
  }

  async function command(kind: 'cancel' | 'stop', turnID?: string) {
    if (stoppingNow.current) return
    if (kind === 'cancel' && !turnID) {
      setSendError('正在同步当前回合，请稍后再试')
      return
    }
    stoppingNow.current = true
    setPanel(null)
    setStopping(true)
    setSendError('')
    try {
      if (kind === 'stop') await api.stop(gateway, token, ref)
      else if (turnID) await api.cancel(gateway, token, ref, turnID)
      await load('action')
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
      await forgetLocalTitle(scope, session)
      setTitles(await loadTitles(scope))
      setPanel(current => current === 'rename' ? null : current)
      const shared = changed?.result.title
      if (shared !== undefined) {
        setSession(current => current && refOf(current) === sessionKey
          ? { ...current, title: shared || current.original_title, custom_title: shared || undefined }
          : current)
      }
    } catch (error) {
      setPanel(current => current === 'rename' ? null : current)
      setSendError(errorMessage(error))
    }
  }

  async function toggleArchive() {
    setPanel(null)
    setSending(true)
    setSendError('')
    try {
      await api.archive(gateway, token, ref, !session?.archived)
      leaveConversation()
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
    } finally {
      setSending(false)
    }
  }

  const historyBusy = history ? summary.busy : olderBusy
  const historyError = history ? summary.error : olderError
  const pager = useConversationPager({
    listRef, turns, view, firstTurn, before: history ? history.before : olderHistory.before,
    atBottomRef: atBottom, userMovedRef: userMoved,
    hasOlder, olderError: historyError, loadOlder: history ? summary.older : loadOlder, setNewAt,
  })
  const { showJump } = pager



  if (!valid) return <Redirect href="/" />
  if (!token) return <Redirect href="/settings" />

  const override = session?.custom_title || titles[sessionKey]
  const sessionCost = cost?.key === sessionKey ? cost.value : null
  const loadingHistory = hydratedView !== view || (loading && !transcript && !history?.rows.length)
  const heading = override || (session ? title(session) : params.title || '会话')
  const subtitle = [ref.engine, ref.machine, session?.model].filter(Boolean).join(' · ')
  const targetLabel = [session && sessionLocation(session), ref.machine, ref.engine].filter(Boolean).join(' · ')
  const syncing = reconnecting && !connected
  const readOnly = !authorizedResults || completionOnly(ref)
  const managed = !readOnly && !!session?.managed_id
  const queuedItems = !readOnly && queued.session === sessionKey ? queued.items : []
  const canEditApproval = !readOnly && !approvalSaving && !sending && !stopping && !running && !activeTurn && !queuedItems.length &&
    !!session?.managed_id && !!approval && !!approvalOptions?.length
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
            onPress={leaveConversation}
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
            accessibilityLabel={`${heading}，${targetLabel}，${detailsOpen ? '收起' : '展开'}会话详情`}
            style={({ pressed }) => [
              styles.titleButton,
              { backgroundColor: pressed ? c.hover : 'transparent' },
            ]}
          >
            <View style={{ flex: 1, minWidth: 0, gap: 2 }}>
              <Text style={[styles.h1, { color: c.text }]} numberOfLines={1}>{heading}</Text>
              {!detailsOpen || syncing ? (
                <Text numberOfLines={1} style={{ color: syncing ? c.warning : c.muted, fontSize: 12, lineHeight: 17 }}>
                  {syncing ? '实时连接重连中…' : targetLabel}
                </Text>
              ) : null}
            </View>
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
            onPress={() => setPanel('menu')}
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
                  onPress={() => setPanel('cost')}
                  hitSlop={{ top: 12, bottom: 12 }}
                  accessibilityRole="button"
                  accessibilityLabel="查看本轮会话费用"
                  style={({ pressed }) => [styles.costPill, { backgroundColor: pressed ? c.hover : c.sidebar }]}
                >
                  <Text style={{ color: c.muted, fontSize: 11 }}>
                    {sessionPrice(sessionCost)}
                  </Text>
                </Pressable>
              ) : null}
              {session?.cwd ? (
                <Text
                  style={[styles.cwd, { color: c.muted }]}
                  numberOfLines={1}
                  accessibilityRole="button"
                  accessibilityLabel={`查看完整工作目录，${session.cwd}`}
                  onPress={() => Alert.alert('工作目录', session.cwd)}
                >
                  {shortPath(session.cwd)}
                </Text>
              ) : (
                <View style={{ flex: 1 }} />
              )}
              <Pressable disabled={!canEditApproval} onPress={editApproval} hitSlop={8}
                accessibilityRole={canEditApproval ? 'button' : 'text'}>
                <Text style={{ color: canEditApproval ? c.accent : c.muted, fontSize: 12 }}>
                  权限 · {approvalSaving ? '保存中…' : session?.managed_id ? policy[approval ?? ''] ?? '未同步' : '原生 CLI 管理'}
                  {canEditApproval ? ' · 修改' : ''}
                </Text>
              </Pressable>
            </View>
            {session && !readOnly ? <SessionAgents session={session} scope={scope} /> : null}
          </View>
        ) : null}
        {liveTurn && tone === 'run' && (showJump || detailsOpen) ? <LiveProgress turn={liveTurn} /> : null}
      </View>

      <View style={{ flex: 1 }}>
        <View ref={pager.viewport} collapsable={false} style={{ flex: 1 }}>
          {/* Until the chosen view's cache hydrates, the transcript below is
              still the previous view's; show a placeholder rather than stale
              turns. */}
          {loadingHistory && !hasOutgoing && !(opening && !transcript) ? (
            <ActivityIndicator style={{ marginTop: 40 }} color={c.muted} />
          ) : error && !transcript && !opening && !hasOutgoing && !history?.rows.length ? (
            <View style={styles.failure}>
              <Text style={[styles.failureText, { color: c.danger }]}>{error}</Text>
              <Pressable
                onPress={() => void load('silent')}
                accessibilityRole="button"
                style={[styles.retry, { borderColor: c.border }]}
              >
                <Text style={{ color: c.text, fontSize: 13 }}>重试</Text>
              </Pressable>
            </View>
          ) : (
            <SessionLinks origin={ref}>
            <FileLinkContext.Provider value={fileLinks}>
            <ResultMediaContext.Provider value={authorizedResults ? resultMedia : null}>
            <FlatList
              ref={listRef}
              data={conversationItems}
              onViewableItemsChanged={onVisible}
              viewabilityConfig={turnViewability}
              keyExtractor={(item) => item.key}
              renderItem={({ item }) => 'readThrough' in item
                ? <View style={styles.readMarker} />
                : <TurnRow turn={item} promptRefs={pager.promptRefs} interaction={item.running ? interactionLabel(live) : undefined}
                    loadDetail={canLoad && authorizedResults && view === 'default' ? loadDetail : undefined}
                    result={item.id ? turnResults.get(item.id) : undefined} />}
              ListHeaderComponent={
                <View>
                  {opening && !formal.events.some(e => e.type === 'user') ? <EchoRow {...opening} state="已发送" /> : null}
                  {fillingHistory ? (
                    <ActivityIndicator size="small" color={c.muted} />
                  ) : hasOlder && (
                    <View style={styles.historyHeader}>
                      {historyError && <Text style={[styles.historyError, { color: c.danger }]}>{historyError}</Text>}
                      <Pressable
                        accessibilityRole="button"
                        accessibilityState={{ busy: historyBusy, disabled: historyBusy }}
                        disabled={historyBusy}
                        onPress={pager.earlier}
                        style={({ pressed }) => [styles.historyAction, pressed && { backgroundColor: c.hover }]}
                      >
                        {historyBusy && <ActivityIndicator size="small" color={c.muted} />}
                        <Text style={{ color: c.text, fontSize: 13 }}>
                          {historyBusy ? '正在加载更早消息…' : historyError ? '重试加载更早消息' : '加载更早消息'}
                        </Text>
                      </Pressable>
                    </View>
                  )}
                  {error ? (
                    <Text style={[styles.banner, { color: c.danger, backgroundColor: c.sidebar }]}>
                      {error}
                    </Text>
                  ) : null}
                </View>
              }
              ListEmptyComponent={opening || hasOutgoing ? undefined :
                <Text style={[styles.empty, { color: c.muted }]}>还没有消息</Text>
              }
              ListFooterComponent={
                <>
                  {echoes.items.map(echo => (
                    <EchoRow key={echo.id} text={echo.text} at={echo.at} images={echo.images}
                      pending={!echo.accepted} state={echo.accepted ? '已发送' : '发送中'} />
                  ))}
                  {pending?.kind === 'send' && !echoes.items.some(echo => echo.id === pending.id) && (
                    <EchoRow key={pending.id} text={pending.text} at={new Date(pending.created).toISOString()}
                      images={pending.images} pending={delivery.checking} state="待确认" />
                  )}
                  <UsageFooter events={transcript?.events ?? []} />
                </>
              }
              contentContainerStyle={[styles.listContent, styles.pagedContent]}
              refreshControl={
                <RefreshControl
                  refreshing={refreshing}
                  onRefresh={() => void refresh()}
                  tintColor={c.muted}
                />
              }
              keyboardShouldPersistTaps="handled"
              keyboardDismissMode="interactive"
              {...pager.listProps}
              maintainVisibleContentPosition={showJump ? { minIndexForVisible: 0 } : undefined}
            />
            {pager.visible ? <ConversationPager {...pager.controls} first={firstTurn} /> : null}
            </ResultMediaContext.Provider>
            </FileLinkContext.Provider>
            </SessionLinks>
          )}

          {showJump && hydratedView === view && transcript ? (
            <Pressable
              onPress={pager.controls.onLatest}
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
          <MessageQueue items={queuedItems} sending={sending || recovering || delivery.checking} onSteer={steerQueued} onRemove={takeBackQueued} />
        ) : null}

        {managed && running && transcript && <AgentActions actions={requests.items}
          gateway={gateway} token={token} session={ref} />}
        {!readOnly && recovering && <PendingDelivery delivery={delivery} />}
        {!readOnly && (
          <>
          {unsent && (
            <Pressable onPress={() => restoreDraft(unsent, true)} disabled={sending || recovering} accessibilityRole="button">
              <Text numberOfLines={1} style={{ color: c.accent, padding: 12 }}>
                切换草稿 · {unsent.text || '图片'}
              </Text>
            </Pressable>
          )}
          <Composer
            key={composerVersion}
            posting={posting}
            session={sessionKey}
            connection={isCurrentConnection}
            sending={sending || delivery.checking || recovering}
            canQueue={managed && running}
            queueOnly={!steerCapable(!!(modelChoice && modelChoice !== sessionModel) || !!(effortChoice && effortChoice !== sessionEffort))}
            canSteerImages={canSteerImages}
            error={sendError}
            notice={notice || queueError}
            stopDisabled={!managed || !runningTurnID}
            stopping={stopping}
            onStop={running ? () => void command('cancel', runningTurnID) : undefined}
            modelLabel={models.length ? modelLabel : undefined}
            effortLabel={incompatibleEffort ? '请选择思考等级' : efforts.length ? effortLabel(effortText || '默认') : undefined}
            fast={canFast ? serviceTier || 'inherited' : undefined}
            onPickSettings={() => setPicker('settings')}
            onSend={send}
          />
          </>
        )}
        <KeyboardInset />
      </View>

      <FilePreview
        visible={fileTarget !== null}
        gateway={gateway}
        token={token}
        session={ref}
        target={fileTarget}
        onClose={() => setFileTarget(null)}
      />

      <Sheet visible={panel !== null} page={panel ?? undefined} fullScreen={panel === 'terminal'} onClose={closePanel}
        title={panel === 'rename' ? '重命名会话' : panel === 'cost' ? '用量与费用' : heading}>
        {panel === 'menu' && (
          <ScrollView style={{ maxHeight: 520 }} contentContainerStyle={{ paddingBottom: 4 }}>
            <SheetSection>
              {!readOnly && session ? (
                <MenuRow
                  label="重命名会话"
                  icon={<Pencil size={16} color={c.text} strokeWidth={1.7} />}
                  onPress={() => {
                    setRenameText(heading)
                    setPanel('rename')
                  }}
                />
              ) : null}
              <MenuRow
                label={view === 'full' ? '隐藏工具详情' : '显示工具详情'}
                onPress={() => { setView(view === 'full' ? 'default' : 'full'); setPanel(null) }}
              />
              <MenuRow
                label="用量与费用"
                icon={<Wallet size={16} color={c.text} strokeWidth={1.7} />}
                onPress={() => setPanel('cost')}
              />
              {managed && running ? (
                <MenuRow
                  label="取消当前回合"
                  disabled={!runningTurnID || stopping}
                  icon={<CircleSlash size={17} color={c.text} strokeWidth={1.7} />}
                  onPress={() => confirmCommand('cancel')}
                />
              ) : null}
              {managed && running ? (
                <MenuRow
                  label="停止会话"
                  icon={<Square size={16} color={c.danger} strokeWidth={1.7} />}
                  danger
                  onPress={() => confirmCommand('stop')}
                />
              ) : null}
              {!readOnly && !running && session && Platform.OS !== 'web' && (
                <MenuRow
                  label="打开终端"
                  icon={<Terminal size={17} color={c.text} strokeWidth={1.7} />}
                  onPress={() => setPanel('terminal')}
                />
              )}
              {!readOnly && (
                <MenuRow
                  label={session?.archived ? '取消归档' : ref.engine === 'agy' ? '在 oneAgent 中归档' : '归档会话'}
                  icon={<Archive size={17} color={c.text} strokeWidth={1.7} />}
                  onPress={() => void toggleArchive()}
                />
              )}
              {session && !readOnly && (
                <>
                  <MenuRow label="定时任务" onPress={() => {
                    setPanel(null)
                    router.push({ pathname: '/workflows', params: { machine: session.machine, engine: session.engine, nativeID: session.native_id } })
                  }} />
                  <MenuRow label="GitHub PR" onPress={() => {
                    setPanel(null)
                    router.push({ pathname: '/workflows', params: { mode: 'pull', machine: session.machine, engine: session.engine, nativeID: session.native_id } })
                  }} />
                </>
              )}
              <MenuRow
                label="刷新"
                icon={<RefreshCw size={17} color={c.text} strokeWidth={1.7} />}
                onPress={() => {
                  setPanel(null)
                  void load('silent')
                }}
              />
            </SheetSection>
          </ScrollView>
        )}
        {panel === 'terminal' && token && (
          <RemoteTerminal gateway={gateway} token={token} session={ref} onClose={closePanel} />
        )}
        {panel === 'rename' && (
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
        )}
        {panel === 'cost' && (
          <ScrollView style={{ flexShrink: 1 }} contentContainerStyle={{ padding: 16, gap: 12 }}>
            {sessionCost && sessionCost.calls > 0 ? (
              <UsageReport key={sessionKey} rows={sessionCost.models?.length ? sessionCost.models
                : [{ ...sessionCost, model: '全部模型', priced: !sessionCost.unpriced?.length }]} />
            ) : (
              <Text style={{ color: c.muted, fontSize: 13 }}>这段对话还没有用量明细。</Text>
            )}
          </ScrollView>
        )}
      </Sheet>

      <ModelEffortSheets picker={picker} models={modelOptions} efforts={effortOptions}
        model={selectedModel} effort={effortText} onModel={chooseModel} onClose={() => setPicker(null)}
        fast={canFast ? { active: serviceTier === 'priority', inherited: serviceTier === '', onToggle: toggleFast } : undefined}
        onEffort={level => setEffortPick({ session: sessionKey, value: level })} />
      {originalImage && <OriginalImageModal connection={resultConnection} target={originalImage.target} gallery={originalImage.gallery} onClose={() => setOriginalImage(undefined)} />}
    </View>
  )
}

// The inline trace covers normal reading. Repeat progress when browsing history or details.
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
      <ActivityIndicator size="small" color={c.running} />
      <Text style={[styles.liveText, { color: c.muted }]} numberOfLines={1}>
        正在执行{elapsed ? ` · ${elapsed}` : ''}{tool ? ` · ${oneLine(tool, 48)}` : ''}
      </Text>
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
    width: 44,
    height: 44,
    borderRadius: 22,
    alignItems: 'center',
    justifyContent: 'center',
  },
  titleButton: {
    flex: 1,
    minWidth: 0,
    minHeight: 44,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingHorizontal: 2,
    borderRadius: 8,
  },
  h1: {
    minWidth: 0,
    fontSize: 17,
    lineHeight: 23,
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
    flexShrink: 1,
    fontSize: 13,
  },

  cwd: {
    flex: 1,
    paddingVertical: 14,
    fontSize: 12,
    lineHeight: 17,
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
  pagedContent: { paddingRight: 44 },
  readMarker: { height: 1 },
  historyHeader: { alignItems: 'center', marginBottom: 8 },
  historyError: { alignSelf: 'stretch', fontSize: 13, lineHeight: 19 },
  historyAction: {
    minHeight: 44,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 8,
    paddingHorizontal: 12,
    borderRadius: 8,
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
