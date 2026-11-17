import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ActivityIndicator,
  Alert,
  FlatList,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from 'react-native'
import { Redirect, router, useFocusEffect, useLocalSearchParams } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { Archive, ArrowDown, ChevronLeft, CircleSlash, Ellipsis, RefreshCw, Square } from 'lucide-react-native'

import { Composer } from '@/components/Composer'
import { EventRow, UsageFooter } from '@/components/EventRow'
import { Segmented } from '@/components/Segmented'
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
} from '@/lib/api'
import { useAuth } from '@/lib/auth'
import {
  clock,
  effortLabel,
  isLive,
  shortPath,
  statusLabel,
  statusTone,
  title,
} from '@/lib/format'
import { applyTranscript, useGatewayStream } from '@/lib/stream'
import { useTheme } from '@/lib/theme'

export default function SessionScreen() {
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
  const [transcript, setTranscript] = useState<Transcript | null>(null)
  const [view, setView] = useState<'chat' | 'full'>('chat')
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [sendError, setSendError] = useState('')
  const [sending, setSending] = useState(false)
  const [menuOpen, setMenuOpen] = useState(false)
  // The session whose history the user scrolled away from. Keying it by the
  // session means a route change hides the button without an effect writing
  // state during the render that opened the new conversation.
  const [jumpAt, setJumpAt] = useState<string | null>(null)
  const [machineInfo, setMachineInfo] = useState<MachineInfo | null>(null)
  const [sessionModel, setSessionModel] = useState('')
  const [sessionEffort, setSessionEffort] = useState('')
  const [modelChoice, setModelChoice] = useState('')
  const [effortChoice, setEffortChoice] = useState('')
  const [picker, setPicker] = useState<'model' | 'effort' | null>(null)

  const seq = useRef(0)
  const listRef = useRef<FlatList<TranscriptEvent>>(null)
  // The conversation opens at its newest message. Until the user drags the
  // list, every layout pass follows the end; after a drag, only a list already
  // at the bottom keeps following. Measuring distance before that would let
  // the first layout pass claim the user had scrolled away.
  const atBottom = useRef(true)
  const userMoved = useRef(false)

  const sessionKey = refOf(ref)
  const showJump = jumpAt === sessionKey
  // What a reconnect resumes from, and the view the socket is subscribed to.
  const cursor = useRef(0)
  const subscribedView = useRef<'chat' | 'full' | null>(null)
  useEffect(() => {
    cursor.current = transcript?.next_cursor ?? 0
  }, [transcript])

  // Only the session in front holds a socket. Leaving it closes the watch, so
  // a stack of visited sessions does not keep waking up.
  const [focused, setFocused] = useState(false)
  useFocusEffect(
    useCallback(() => {
      setFocused(true)
      return () => setFocused(false)
    }, []),
  )

  // The transcript is pushed over one socket per open session. A first watch
  // asks for the newest window; a reconnect asks for what follows the last
  // cursor this screen already has, so the history is neither refetched nor
  // duplicated. The HTTP load still seeds the first paint and runs slowly while
  // the socket is down.
  const { send: streamSend, connected } = useGatewayStream(gateway, token ?? '', focused, {
    onMessage: (message) => {
      if (message.session !== sessionKey) return
      if (message.type === 'transcript') {
        seq.current++
        setTranscript((current) => applyTranscript(current, message))
        const status = message.status
        if (status) {
          setSession((current) => (current ? { ...current, status } : current))
        }
        setError('')
      } else if (message.type === 'error') {
        setError(message.message || '同步失败')
      }
    },
    onOpen: (send) => {
      subscribedView.current = view
      send({ op: 'watch', session: sessionKey, view, after: cursor.current, tail: 200 })
    },
  })

  const load = useCallback(
    async (mode: 'initial' | 'silent') => {
      if (!valid || !token) return
      const mine = ++seq.current
      if (mode === 'initial') setLoading(true)
      try {
        const [row, tr] = await Promise.all([
          api.get(gateway, token, ref),
          api.events(gateway, token, ref, view, 200),
        ])
        if (mine !== seq.current) return
        setSession(row)
        setTranscript(tr)
        setSessionModel(row.model ?? '')
        setSessionEffort(row.effort ?? '')
        setModelChoice((current) => current || row.model || '')
        setEffortChoice((current) => current || row.effort || '')
        setError('')
        // The HTTP page replaced what the socket had sent. Have the server
        // rebuild its window too, so its next delta starts from what is shown
        // rather than replaying rows this page already holds.
        streamSend({ op: 'watch', session: sessionKey, view, after: 0, tail: 200, reset: true })
      } catch (caught) {
        if (mine !== seq.current) return
        setError(errorMessage(caught))
        if (caught instanceof ApiError && caught.status === 401) void signOut()
      } finally {
        // A push that arrived first may have taken over the transcript; the
        // spinner still has to end.
        setLoading(false)
      }
    },
    [valid, gateway, token, ref, view, sessionKey, streamSend, signOut],
  )

  // The chat and tool views are different windows over the same events, so a
  // cursor from one cannot extend the other. Switching asks for a fresh window
  // and the reset replaces what is on screen.
  useEffect(() => {
    if (!valid || subscribedView.current === view) return
    subscribedView.current = view
    if (connected) streamSend({ op: 'watch', session: sessionKey, view, after: 0, tail: 200 })
  }, [connected, valid, streamSend, sessionKey, view])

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

  // The machine reports each installed CLI's models and the efforts that CLI
  // accepts. Without it the composer keeps the session's current settings and
  // hides the pickers rather than guessing.
  useEffect(() => {
    if (!valid || !token || !ref.machine) return
    let active = true
    api
      .machine(gateway, token, ref.machine)
      .then((info) => {
        if (active) setMachineInfo(info)
      })
      .catch((caught) => {
        if (caught instanceof ApiError && caught.status === 401) void signOut()
      })
    return () => {
      active = false
    }
  }, [valid, gateway, token, ref.machine, signOut])

  const rows = useMemo<TranscriptEvent[]>(() => {
    const events = [...(transcript?.events ?? [])]
    for (const pending of transcript?.pending ?? []) events.push(pending)
    return events
  }, [transcript])

  const live = {
    status: transcript?.status || session?.status || '',
    incomplete_reason: session?.incomplete_reason,
  }
  const tone = statusTone(live)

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
    setModelChoice(id)
    const next = models.find((model) => model.id === id)
    const accepted = next?.efforts?.length
      ? next.efforts
      : (cli?.capabilities?.efforts ?? [])
    if (accepted.length && effortChoice && !accepted.includes(effortChoice)) {
      setEffortChoice('')
    }
    setPicker(null)
  }

  async function send(text: string, queue: boolean): Promise<boolean> {
    setSending(true)
    setSendError('')
    try {
      const model = modelChoice && modelChoice !== sessionModel ? modelChoice : undefined
      const effort = effortChoice && effortChoice !== sessionEffort ? effortChoice : undefined
      await api.send(gateway, token, ref, text, { queue, model, effort })
      setSessionModel(modelChoice || sessionModel)
      setSessionEffort(effortChoice || sessionEffort)
      atBottom.current = true
      await load('silent')
      return true
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setSendError(errorMessage(caught))
      return false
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
  const managed = !!session?.managed_id
  const running = isLive(live)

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
          <Segmented
            value={view}
            onChange={setView}
            options={[
              { value: 'chat', label: '对话' },
              { value: 'full', label: '工具' },
            ]}
          />
        </View>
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
            <FlatList
              ref={listRef}
              data={rows}
              keyExtractor={(_, index) => String(index)}
              renderItem={({ item }) => <EventRow event={item} />}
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
              ListFooterComponent={<UsageFooter events={transcript?.events ?? []} />}
              contentContainerStyle={styles.listContent}
              keyboardShouldPersistTaps="handled"
              keyboardDismissMode="interactive"
              onLayout={() => {
                if (!userMoved.current) listRef.current?.scrollToEnd({ animated: false })
              }}
              onContentSizeChange={() => {
                if (!userMoved.current || atBottom.current) {
                  listRef.current?.scrollToEnd({ animated: false })
                }
              }}
              onScrollBeginDrag={() => {
                userMoved.current = true
              }}
              onScroll={(event) => {
                if (!userMoved.current) return
                const { contentOffset, contentSize, layoutMeasurement } = event.nativeEvent
                const distance =
                  contentSize.height - contentOffset.y - layoutMeasurement.height
                atBottom.current = distance < 80
                setJumpAt(distance >= 80 ? sessionKey : null)
              }}
              scrollEventThrottle={100}
            />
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

        <Composer
          sending={sending}
          canQueue={managed}
          error={sendError}
          modelLabel={models.length ? `模型 ${modelLabel}` : undefined}
          effortLabel={efforts.length ? `思考 ${effortLabel(effortText || '默认')}` : undefined}
          onPickModel={() => setPicker('model')}
          onPickEffort={() => setPicker('effort')}
          onSend={send}
        />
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
          <MenuRow
            label={session?.archived ? '取消归档' : '归档会话'}
            detail={session?.archived ? undefined : '从列表移出，记录仍然保留'}
            icon={<Archive size={17} color={c.text} strokeWidth={1.7} />}
            onPress={() => void toggleArchive()}
          />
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
                setEffortChoice(level)
                setPicker(null)
              }}
            />
          ))}
        </SheetSection>
      </Sheet>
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
