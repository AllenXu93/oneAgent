import { createContext, useContext, useEffect, useRef, useState, type ReactNode } from 'react'
import { ActivityIndicator, Pressable, StyleSheet, Text, View } from 'react-native'
import { ImageOff } from 'lucide-react-native'

import { api, refOf, type Ref } from '@/lib/api'
import { assetStatus, resolveMessageImages, resultImageCacheKey, validTurnID, type AssetStatus, type MessagePart, type TurnResult } from '@/lib/results'
import {
  beginResultImageRequest,
  finishResultImageRequest,
  getResultImageSlotOutcome,
  hasActiveSlotRequest,
  isResultImageRequestValid,
  isResultImageTokenScopeCurrent,
  readResultImage,
  recordResultImageSlotOutcome,
  recordResultImageSuccess,
  retainResultImageSlot,
  revokeResultImage,
  saveResultImageWithToken,
  subscribeResultImageSlot,
  subscribeResultImageSlotKey,
  wasResultImagePreviewFallback,
} from '@/lib/resultFiles'
import { loadResultImage, type ResultImageState } from '@/lib/resultImageLoader'
import { purgeResults, readResult } from '@/lib/resultCache'
import { useTheme } from '@/lib/theme'
import { MarkdownView } from './MarkdownView'
import { messageThumbnailSize, SafeThumbnail } from './SafeThumbnail'

export interface ResultConnection {
  gateway: string
  token: string
  scope: string
  session: Ref
  online: boolean
  turnResults?: ReadonlyMap<string, TurnResult>
}

export interface PictureTarget {
  id: string
  name?: string
  version?: string
  turnID?: string
}

export const ResultMediaContext = createContext<{
  connection: ResultConnection
  openImage: (image: PictureTarget, gallery?: PictureTarget[]) => void
} | null>(null)

type PictureState = ResultImageState

const resultImageDeps = {
  fetchAttachment: api.attachment,
  purgeResults,
  readResultImage,
  beginResultImageRequest,
  finishResultImageRequest,
  hasActiveSlotRequest,
  isResultImageTokenScopeCurrent,
  isResultImageRequestValid,
  saveResultImageWithToken,
  revokeResultImage,
  recordResultImageSuccess,
  recordResultImageSlotOutcome,
  getResultImageSlotOutcome,
  subscribeResultImageSlot,
  subscribeResultImageSlotKey,
  wasResultImagePreviewFallback,
}

export function useResultImage(
  connection: ResultConnection | undefined, target: PictureTarget | undefined, thumbnail: boolean,
  attempt = 0,
): PictureState {
  const gateway = connection?.gateway
  const token = connection?.token
  const scope = connection?.scope
  const online = connection?.online
  const machine = connection?.session.machine
  const engine = connection?.session.engine
  const nativeID = connection?.session.native_id
  const id = target?.id
  const turnID = validTurnID(target?.turnID)
  const summary = turnID ? connection?.turnResults?.get(turnID) : undefined
  const version = target?.version ?? summary?.images?.find(image => image.id === id)?.version
  const [state, setState] = useState<{ key: string; attempt: number; value: PictureState }>()
  const slotIdentity = JSON.stringify([scope, machine, engine, nativeID, id, turnID ?? '', thumbnail])
  const imageKey = JSON.stringify([scope, machine, engine, nativeID, id, turnID ?? '', version, thumbnail])
  const currentValue = state?.key === imageKey
    ? (state.attempt === attempt || state.value.uri ? state.value : undefined)
    : undefined
  const retainThumb = thumbnail || (!currentValue?.uri && !currentValue?.error) || Boolean(currentValue?.previewFallback)
  const retainedPreviewFallbackRef = useRef<boolean | undefined>(undefined)
  const retainedIdentityRef = useRef({ slotIdentity, imageKey })
  useEffect(() => {
    if (retainedIdentityRef.current.imageKey !== imageKey) {
      const sameSlotVersionChange = retainedIdentityRef.current.slotIdentity === slotIdentity
      retainedIdentityRef.current = { slotIdentity, imageKey }
      retainedPreviewFallbackRef.current = sameSlotVersionChange ? false : undefined
    }
  }, [slotIdentity, imageKey])
  useEffect(() => {
    if (!scope || !machine || !engine || !nativeID || !id || !retainThumb) return
    const sessionRef = refOf({ machine, engine, native_id: nativeID })
    return retainResultImageSlot(scope, sessionRef, resultImageCacheKey(id, true, turnID, version))
  }, [scope, machine, engine, nativeID, id, turnID, version, retainThumb])
  useEffect(() => {
    if (!gateway || !token || !scope || !machine || !engine || !nativeID || !id) return
    const session = { machine, engine, native_id: nativeID }
    const controller = new AbortController()
    const set = (value: PictureState) => {
      if (controller.signal.aborted) return
      retainedPreviewFallbackRef.current = !thumbnail && Boolean(value.previewFallback)
      setState({ key: imageKey, attempt, value })
    }
    const load = (expected?: string) => loadResultImage({
      gateway,
      token,
      scope,
      session,
      id,
      turnID,
      version: expected,
      thumbnail,
      online,
      retainedPreviewFallback: retainedPreviewFallbackRef.current,
      signal: controller.signal,
      onState: set,
      deps: resultImageDeps,
    })
    if (!online && turnID && !version) {
      void readResult(scope, refOf(session), turnID).then(cached => {
        if (!controller.signal.aborted) return load(cached?.images?.find(image => image.id === id)?.version)
      })
    } else {
      void load(version)
    }
    return () => controller.abort()
  }, [gateway, token, scope, online, machine, engine, nativeID, id, turnID, version, thumbnail, imageKey, attempt])
  const enabled = Boolean(gateway && token && scope && machine && engine && nativeID && id)
  return currentValue ?? { loading: enabled }
}

export function InlinePicture({ target, status, gallery }: { target?: PictureTarget; status?: AssetStatus; gallery?: PictureTarget[] }) {
  const { c } = useTheme()
  const media = useContext(ResultMediaContext)
  const ready = status === undefined || status === 'ready'
  const connection = media?.connection
  const retryKey = (status === 'missing' || ready) && target && connection
    ? JSON.stringify([connection.scope, refOf(connection.session), target.turnID, target.id, target.version])
    : undefined
  const [retry, setRetry] = useState<{ key: string; attempt: number }>()
  const attempt = retry && retry.key === retryKey ? retry.attempt : 0
  const picture = useResultImage(connection, ready || attempt ? target : undefined, true, attempt)
  if (!media) return null
  // An offline fallback cannot confirm that a missing attachment is available again.
  const uri = ready || !picture.offline ? picture.uri : undefined
  const canOpen = !!target && (ready || !!uri)
  const canRetry = !!retryKey && !uri && !picture.loading && (!ready || !!picture.error)
  const enabled = canOpen || canRetry
  return (
    <View style={styles.inline}>
      <Pressable
        disabled={!enabled}
        onPress={() => {
          if (canRetry && retryKey) setRetry({ key: retryKey, attempt: attempt + 1 })
          else if (canOpen && target) media.openImage(target, ready ? gallery : undefined)
        }}
        accessibilityRole={enabled ? 'button' : undefined}
        accessibilityLabel={canRetry ? '重新加载图片' : canOpen ? target?.name || '查看原图' : assetStatus(status)}
        style={[styles.thumb, { backgroundColor: c.bubble, borderColor: c.border }]}
      >
        {uri ? (
          <SafeThumbnail uri={uri} fileName={target?.name} style={styles.image} resizeMode="contain" />
        ) : picture.loading ? (
          <ActivityIndicator size="small" color={c.muted} />
        ) : (
          <View style={{ alignItems: 'center', gap: 5, padding: 8 }}>
            <ImageOff size={18} color={c.muted} />
            <Text numberOfLines={2} style={{ color: c.muted, fontSize: 12 }}>{picture.error || (target || status ? assetStatus(status) : '图片不可用')}</Text>
            {canRetry ? <Text style={{ color: c.text, fontSize: 12 }}>点击重试</Text> : null}
          </View>
        )}
      </Pressable>
    </View>
  )
}

export function MessageParts({ parts, text, turnID, renderText }: {
  parts?: MessagePart[]
  text: string
  turnID?: string
  renderText?: (text: string) => ReactNode
}) {
  const { c } = useTheme()
  const media = useContext(ResultMediaContext)
  const render = renderText ?? ((value: string) => <MarkdownView value={value} />)
  if (!parts?.length) return <>{render(text)}</>
  const normalizedTurnID = validTurnID(turnID)
  // Some older pages carry the caption only in text and the slots only in parts.
  const ordered = text?.trim() && !parts.some(part => part.type === 'text' && part.text?.trim())
    ? [{ type: 'text' as const, text }, ...parts] : parts
  const resolved = resolveMessageImages(ordered, normalizedTurnID ? media?.connection.turnResults?.get(normalizedTurnID) : undefined)
  const seen = new Set<string>()
  const gallery: PictureTarget[] = []
  for (const part of resolved) {
    if (part.type !== 'image' || !part.attachment_id) continue
    if (part.status !== undefined && part.status !== 'ready') continue
    const key = `${part.attachment_id}:${normalizedTurnID ?? ''}:${part.version ?? ''}`
    if (seen.has(key)) continue
    seen.add(key)
    gallery.push({
      id: part.attachment_id,
      version: part.version,
      ...(normalizedTurnID ? { turnID: normalizedTurnID } : {}),
    })
  }
  return (
    <View style={{ gap: 5 }}>
      {resolved.map((part, index) => {
        if (part.type === 'text') return part.text?.trim() ? <View key={`text:${index}`}>{render(part.text)}</View> : null
        if (part.type !== 'image') return null
        return <InlinePicture key={`image:${part.attachment_id ?? ''}:${index}`}
          status={part.status}
          gallery={gallery.length > 1 ? gallery : undefined}
          target={part.attachment_id ? {
            id: part.attachment_id,
            version: part.version,
            ...(normalizedTurnID ? { turnID: normalizedTurnID } : {}),
          } : undefined} />
      })}
      {!!parts.length && !parts.some(part => part.type === 'image' || part.type === 'text') && (
        <Text style={{ color: c.muted }}>消息内容暂不可显示</Text>
      )}
    </View>
  )
}

const styles = StyleSheet.create({
  inline: { alignItems: 'flex-start' },
  thumb: { ...messageThumbnailSize, borderRadius: 8, borderWidth: StyleSheet.hairlineWidth, alignItems: 'center', justifyContent: 'center', overflow: 'hidden' },
  image: { width: '100%', height: '100%' },
})
