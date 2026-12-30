import { useCallback, useLayoutEffect, useRef, useState } from 'react'
import { Alert, Pressable, StyleSheet, Text, View } from 'react-native'
import { useFocusEffect } from 'expo-router'

import { ApiError, errorMessage, type Ref } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { uploadImages } from '@/lib/imageDrafts'
import {
  beginPending, forgetPending, resolvePending, restorePending,
  type Accepted, type PendingSend,
} from '@/lib/pendingSend'
import { useAppForeground } from '@/lib/polling'
import { useTheme } from '@/lib/theme'

type Recovery = { attempt: PendingSend; message: string; retry: boolean }

export function usePendingDelivery(scope: string, ref: Ref | undefined,
  onRecovered: (attempt: PendingSend, result: Accepted) => void, onFailure: (message: string) => void) {
  const { gateway, token, signOut, isCurrentConnection } = useAuth()
  const foreground = useAppForeground()
  const [recovery, setRecovery] = useState<Recovery>()
  const [checking, setChecking] = useState(true)
  const [readError, setReadError] = useState('')
  const [refresh, setRefresh] = useState(0)
  const retryRead = () => setRefresh(n => n + 1)
  const visible = useRef(false)
  const locked = useRef(false)
  const callbacks = useRef({ onRecovered, onFailure })
  useLayoutEffect(() => { callbacks.current = { onRecovered, onFailure } })

  const resolve = useCallback(async (attempt: PendingSend, action: 'first' | 'check' | 'retry') => {
    try {
      const outcome = await resolvePending(scope, gateway, token, attempt, action, uploadImages, isCurrentConnection)
      if (!visible.current || !isCurrentConnection()) return
      if (outcome.state === 'accepted' || outcome.state === 'rejected') {
        await forgetPending(scope, attempt.id)
        if (!visible.current || !isCurrentConnection()) return
        setRecovery(undefined)
        if (outcome.state === 'rejected') {
          callbacks.current.onFailure(outcome.failure)
          return
        }
        if (action !== 'first') callbacks.current.onRecovered(attempt, outcome.accepted)
        return outcome.accepted
      }
      setRecovery({
        attempt, retry: outcome.state !== 'pending',
        message: outcome.state === 'pending' ? '网关仍在处理，请稍后查询'
          : outcome.state === 'upload' ? '上次发送未完成' : '发送结果未知，可用原请求重试',
      })
    } catch (error) {
      if (error instanceof ApiError && error.status === 401) void signOut()
      if (visible.current && isCurrentConnection()) setRecovery({
        attempt, retry: !attempt.submitted,
        message: attempt.submitted ? '结果待确认，暂时无法查询回执' : errorMessage(error),
      })
    }
  }, [gateway, scope, token, signOut, isCurrentConnection])

  useFocusEffect(useCallback(() => {
    if (!foreground || !scope || !token) return
    if (refresh) setReadError('')
    visible.current = true
    let active = true
    if (!locked.current) {
      setChecking(true)
      void restorePending(scope, ref).then(async attempt => {
        if (!active) return
        setReadError('')
        if (attempt) await resolve(attempt, 'check')
        else setRecovery(undefined)
      }).catch(() => {
        if (active) setReadError('无法读取上次发送记录，请重试')
      }).finally(() => {
        if (active) setChecking(false)
      })
    }
    return () => { active = false; visible.current = false }
  }, [foreground, scope, token, ref, resolve, refresh]))

  // A worker may still be starting after the POST timed out. While this
  // conversation is visible only look up its receipt, never repeat the POST.
  useFocusEffect(useCallback(() => {
    if (!foreground || checking || recovery?.attempt.kind !== 'create' || !recovery.attempt.submitted) return
    const timer = setTimeout(() => {
      if (!locked.current && isCurrentConnection()) setRefresh(n => n + 1)
    }, 5000)
    return () => clearTimeout(timer)
  }, [foreground, checking, recovery, isCurrentConnection]))

  async function send(attempt: PendingSend) {
    if (!visible.current || !isCurrentConnection() || checking || locked.current || readError || recovery) return
    locked.current = true
    try {
      await beginPending(scope, attempt)
      return await resolve(attempt, 'first')
    } catch (error) {
      retryRead()
      throw error
    } finally {
      locked.current = false
    }
  }

  async function act(action: 'retry' | 'check' | 'discard') {
    if (!visible.current || !isCurrentConnection() || !recovery || locked.current || checking) return
    locked.current = true
    setChecking(true)
    try {
      if (action === 'discard') {
        await forgetPending(scope, recovery.attempt.id)
        setRecovery(undefined)
      } else await resolve(recovery.attempt, action)
    } catch (error) {
      callbacks.current.onFailure(errorMessage(error))
    } finally {
      locked.current = false
      setChecking(false)
    }
  }

  return { send, recovery, checking, readError, retryRead, act }
}

export function PendingDelivery({ delivery }: { delivery: ReturnType<typeof usePendingDelivery> }) {
  const { c } = useTheme()
  const { recovery, checking, readError, retryRead, act } = delivery
  const draft = recovery?.attempt
  const text = draft?.kind === 'send' ? draft.text : ''
  function button(label: string, onPress: () => void) {
    return <Pressable accessibilityRole="button" disabled={checking} onPress={onPress} style={styles.button}>
      <Text style={{ color: c.accent, fontWeight: '600' }}>{label}</Text>
    </Pressable>
  }
  return (
    <View style={[styles.panel, { backgroundColor: c.sidebar }]}>
      <Text accessibilityLiveRegion="polite" style={{ color: c.warning }}>{checking ? '正在核对发送记录…' : readError || recovery?.message}</Text>
      {draft && (draft.kind === 'send' || draft.uploaded.length < draft.images.length) ? <Text style={{ color: c.text }} numberOfLines={2}>
        {draft.images.length ? `图片 ${draft.uploaded.length}/${draft.images.length} · ` : ''}{text}
      </Text> : null}
      <View style={styles.actions}>
        {readError ? button('重新读取', retryRead) : null}
        {draft?.submitted ? button('查询回执', () => void act('check')) : null}
        {recovery?.retry ? button('继续原请求', () => void act('retry')) : null}
        {draft ? button('放弃记录', () => Alert.alert('放弃本机记录？', '这不会撤销已提交的任务。另行发送可能导致重复执行。', [
          { text: '返回', style: 'cancel' }, { text: '放弃记录', style: 'destructive', onPress: () => void act('discard') },
        ])) : null}
      </View>
    </View>
  )
}

const styles = StyleSheet.create({
  panel: { paddingTop: 10, paddingHorizontal: 14, gap: 4, borderRadius: 12 },
  actions: { flexDirection: 'row', flexWrap: 'wrap', gap: 16 },
  button: { minHeight: 44, justifyContent: 'center' },
})
