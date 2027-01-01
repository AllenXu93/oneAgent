import { useCallback, useMemo, useRef, useState } from 'react'
import { AppState, Pressable, ScrollView, Text, View } from 'react-native'
import { router, useFocusEffect } from 'expo-router'
import { SafeAreaView } from 'react-native-safe-area-context'

import { api, ApiError, errorMessage } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { completionReady, completionRef, completionText, earlierCompletionTurn, readCompletionTurn, visibleTurns, type CompletionTarget } from '@/lib/completions'
import { useConversationStream } from '@/lib/gatewayStream'
import { purgeResults, saveResult } from '@/lib/resultCache'
import type { TurnResult } from '@/lib/results'
import { createSingleFlight } from '@/lib/singleFlight'
import { useTheme } from '@/lib/theme'
import { buildTurns, type Turn } from '@/lib/turns'
import { markRead } from '@/lib/unread'
import { SessionLinks } from './SessionLinks'
import { TurnRow } from './TurnView'
import { ResultMediaContext, type PictureTarget } from './ResultMedia'
import { OriginalImageModal, TurnResultsEntry } from './TurnResults'

export function CompletionTurn({ target, gateway, token, scope }: {
  target: CompletionTarget; gateway: string; token: string; scope: string
}) {
  const { session, turn_id, status } = target
  const { isCurrentConnection } = useAuth()
  const { c } = useTheme()
  const [turn, setTurn] = useState<Turn | null>(null)
  const [limited, setLimited] = useState(false)
  const [canLookBack, setCanLookBack] = useState(false)
  const [searching, setSearching] = useState(false)
  const lookBack = useRef<() => void>(() => {})
  const [error, setError] = useState('')
  const [focused, setFocused] = useState(false)
  const [denied, setDenied] = useState(false)
  const [result, setResult] = useState<TurnResult>()
  const [originalImage, setOriginalImage] = useState<{ target: PictureTarget; gallery?: PictureTarget[] }>()
  const retry = useRef<() => void>(() => {})
  const ref = useMemo(() => completionRef(session)!, [session])

  // A revoked watch invalidates any HTTP page that started before it.
  const accessEpoch = useRef(0)
  const revoke = useCallback(() => {
    accessEpoch.current++
    setCanLookBack(false)
    setDenied(true)
    setTurn(null)
    setResult(undefined)
    setOriginalImage(undefined)
    purgeResults(scope, session)
  }, [scope, session])
  const { connected } = useConversationStream(session, focused && !denied, {
    onOpen: write => write({ op: 'watch', session, tail: 1, turn_id }),
    onMessage: message => {
      const update = message.type === 'turn_results' && message.results?.find(item => item.turn_id === turn_id)
      if (update) {
        setResult(update.result)
        saveResult(scope, session, turn_id, update.result)
      }
      if (message.type === 'error' && [401, 403, 404].includes(message.status_code ?? 0)) {
        setError(message.message || '会话已不可访问')
        revoke()
      }
    },
  })
  const connection = useMemo(() => ({
    gateway, token, scope, session: ref, online: connected,
    turnResults: result ? new Map([[turn_id, result]]) : undefined,
  }), [gateway, token, scope, ref, connected, turn_id, result])
  const media = useMemo(() => ({
    connection,
    openImage: (target: PictureTarget, gallery?: PictureTarget[]) => setOriginalImage({ target, gallery }),
  }), [connection])

  useFocusEffect(useCallback(() => {
    setFocused(true)
    let live = true
    const flight = createSingleFlight()
    let epoch = accessEpoch.current
    let last: Awaited<ReturnType<typeof readCompletionTurn>> = null
    const foreground = () => live && isCurrentConnection() && epoch === accessEpoch.current && AppState.currentState === 'active'
    setSearching(false)
    setCanLookBack(false)
    let done = false
    const viewport = { scope, session, turns: new Set<string>() }
    visibleTurns.current = viewport

    function load(older = false) {
      if (!foreground() || (done && !older)) return
      void flight.run(async signal => {
        const current = () => foreground() && !signal.aborted
        if (!current()) return
        if (older) setSearching(true)
        try {
          const read = (tail: number, before?: number) =>
            api.events(gateway, token, ref, 'full', tail, { before }, signal)
          const page = older && last
            ? await earlierCompletionTurn(turn_id, last, read, current)
            : await readCompletionTurn(turn_id, read, last?.checkpoint, current)
          if (!current() || !page) return
          last = page
          setLimited(page.checkpoint.limited)
          setCanLookBack(!!page.checkpoint.before)
          setError('')
          setDenied(false)
          const result = buildTurns(page.events, status)[0]
          setTurn(result ?? null)
          if (!result && older && !page.checkpoint.limited) setError('已到会话开头，未找到本轮消息')
          const terminal = completionReady(result)
          done = older || page.checkpoint.limited || terminal
          if (result && terminal) {
            viewport.turns.add(turn_id)
            void markRead(session, result.finished, scope, { gateway, token, ref })
          }
        } catch (err) {
          if (!current()) return
          setError(errorMessage(err))
          if (err instanceof ApiError && [401, 403, 404].includes(err.status)) {
            revoke()
            done = true
          }
        } finally {
          if (live && !signal.aborted) setSearching(false)
        }
      })
    }
    lookBack.current = () => load(true)
    retry.current = () => {
      flight.cancel()
      epoch = accessEpoch.current
      done = false
      last = null
      setSearching(false)
      setCanLookBack(false)
      load()
    }
    load()
    const timer = setInterval(load, 5000)
    const sub = AppState.addEventListener('change', state => {
      if (state === 'active') load()
      else {
        flight.cancel()
        setSearching(false)
      }
    })
    return () => {
      setFocused(false)
      live = false
      flight.cancel()
      clearInterval(timer)
      sub.remove()
      if (visibleTurns.current === viewport) visibleTurns.current = null
    }
  }, [gateway, token, scope, session, turn_id, status, ref, revoke, isCurrentConnection]))

  const ready = completionReady(turn)
  return (
    <SafeAreaView style={{ flex: 1, backgroundColor: c.canvas }}>
      <View style={{ flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', padding: 14 }}>
        <Pressable accessibilityRole="button" onPress={() => router.canGoBack() ? router.back() : router.replace('/')}>
          <Text style={{ color: c.accent }}>返回</Text>
        </Pressable>
        <Text style={{ color: c.text, fontWeight: '600' }}>{completionText(target)}</Text>
        <Pressable accessibilityRole="button" onPress={() => router.replace({ pathname: '/session', params: { ...completionRef(session)! } })}>
          <Text style={{ color: c.accent }}>完整会话</Text>
        </Pressable>
      </View>
      <ResultMediaContext.Provider value={media}>
      <ScrollView contentContainerStyle={{ padding: 14, gap: 12 }}>
        {turn ? <SessionLinks origin={ref}><TurnRow turn={turn} result={result} /></SessionLinks> : !denied && <TurnResultsEntry turnID={turn_id} result={result} />}
        {!!error && <Text style={{ color: c.danger }}>{error}</Text>}
        {!denied && canLookBack ? (
          <Pressable accessibilityRole="button" disabled={searching} style={{ minHeight: 44, justifyContent: 'center' }} onPress={() => lookBack.current()}>
            <Text style={{ color: c.accent }}>{searching ? '正在查找…' : '在更早的消息中查找本轮'}</Text>
          </Pressable>
        ) : limited && !denied && <Text style={{ color: c.muted }}>本轮超出最近的消息范围。可打开完整会话继续查找。</Text>}
        {error || (limited && !ready && !canLookBack) ? (
          <Pressable accessibilityRole="button" onPress={() => retry.current()}>
            <Text style={{ color: c.accent }}>重试本轮</Text>
          </Pressable>
        ) : !ready && !limited && <Text style={{ color: c.muted }}>本轮结果正在准备…</Text>}
      </ScrollView>
      </ResultMediaContext.Provider>
      {originalImage && <OriginalImageModal connection={connection} target={originalImage.target} gallery={originalImage.gallery} onClose={() => setOriginalImage(undefined)} />}
    </SafeAreaView>
  )
}
