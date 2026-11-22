import { createContext, useContext, useEffect, useState, type ReactNode } from 'react'
import { ActivityIndicator, Image, Pressable, StyleSheet, Text, View } from 'react-native'
import { ImageOff } from 'lucide-react-native'

import { ApiError, api, errorMessage, refOf, type Ref } from '@/lib/api'
import { assetStatus, imageExtension, type AssetStatus, type MessagePart } from '@/lib/results'
import { deleteResultImage, readResultImage, saveResultImage } from '@/lib/resultFiles'
import { purgeResults } from '@/lib/resultCache'
import { useTheme } from '@/lib/theme'
import { MarkdownView } from './MarkdownView'

export interface ResultConnection {
  gateway: string
  token: string
  scope: string
  session: Ref
  online: boolean
}

export interface PictureTarget {
  id: string
  name?: string
  version?: string
}

export const ResultMediaContext = createContext<{
  connection: ResultConnection
  openImage: (image: PictureTarget) => void
} | null>(null)

interface PictureState {
  uri?: string
  error?: string
  offline?: boolean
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
  const version = target?.version
  const [state, setState] = useState<{ key: string; value: PictureState }>()
  const requestKey = JSON.stringify([scope, machine, engine, nativeID, id, version, thumbnail, attempt])
  useEffect(() => {
    if (!gateway || !token || !scope || !machine || !engine || !nativeID || !id) return
    const session = { machine, engine, native_id: nativeID }
    const ref = refOf(session)
    const cachedKey = JSON.stringify([id, thumbnail])
    const previewKey = JSON.stringify([id, true])
    const controller = new AbortController()
    const cached = readResultImage(scope, ref, cachedKey)
    const preview = thumbnail ? undefined : readResultImage(scope, ref, previewKey)
    const set = (value: PictureState) => {
      if (!controller.signal.aborted) setState({ key: requestKey, value })
    }
    // Validate cached images after reconnect; a server that knows the grant
    // was revoked must take precedence over the device's cached bytes.
    if (!online && cached) {
      const timer = setTimeout(() => set({ uri: cached, offline: true }), 0)
      return () => { clearTimeout(timer); controller.abort() }
    }
    void (async () => {
      try {
        const content = await api.attachment(gateway, token, session, id, thumbnail, controller.signal)
        if (controller.signal.aborted) return
        if (!content || !imageExtension(content.mime) || !content.data) throw new Error('图片数据不可读取')
        const saved = cached ?? await saveResultImage(scope, ref, cachedKey, content, controller.signal).catch(() => undefined)
        set({ uri: saved ?? `data:${content.mime};base64,${content.data}` })
      } catch (error) {
        if (controller.signal.aborted) return
        if (error instanceof ApiError) {
          if ([401, 403].includes(error.status)) {
            purgeResults(scope, ref)
          } else if ([404, 410].includes(error.status)) {
            deleteResultImage(scope, ref, JSON.stringify([id, true]))
            deleteResultImage(scope, ref, JSON.stringify([id, false]))
          } else if ([0, 502, 503, 504].includes(error.status)) {
            const uri = cached || preview
            set({ uri, offline: !!uri, error: cached ? undefined : preview ? '仅有缩略图，原图需要源机在线' : '暂时无法连接图片来源' })
            return
          }
        }
        set({ error: errorMessage(error) })
      }
    })()
    return () => controller.abort()
  }, [gateway, token, scope, online, machine, engine, nativeID, id, version, thumbnail, requestKey, attempt])
  return state?.key === requestKey ? state.value : {}
}

export function InlinePicture({ target, status }: { target?: PictureTarget; status?: AssetStatus }) {
  const { c } = useTheme()
  const media = useContext(ResultMediaContext)
  const ready = status === undefined || status === 'ready'
  const picture = useResultImage(media?.connection, ready ? target : undefined, true)
  const enabled = !!media && !!target && ready
  if (!media) return null
  return (
    <View style={styles.inline}>
      <Pressable
        disabled={!enabled}
        onPress={() => { if (enabled) media.openImage(target) }}
        accessibilityRole={enabled ? 'button' : undefined}
        accessibilityLabel={target?.name || '查看原图'}
        style={[styles.thumb, { backgroundColor: c.bubble, borderColor: c.border }]}
      >
        {picture.uri ? (
          <Image source={{ uri: picture.uri }} style={styles.image} resizeMode="contain" />
        ) : ready && target && !picture.error ? (
          <ActivityIndicator size="small" color={c.muted} />
        ) : (
          <View style={{ alignItems: 'center', gap: 5, padding: 8 }}>
            <ImageOff size={18} color={c.muted} />
            <Text style={{ color: c.muted, fontSize: 12 }}>{picture.error || (target || status ? assetStatus(status) : '图片不可用')}</Text>
          </View>
        )}
      </Pressable>
    </View>
  )
}

export function MessageParts({ parts, text, renderText }: {
  parts?: MessagePart[]
  text: string
  renderText?: (text: string) => ReactNode
}) {
  const { c } = useTheme()
  const render = renderText ?? ((value: string) => <MarkdownView value={value} />)
  if (!parts?.length) return <>{render(text)}</>
  return (
    <View style={{ gap: 5 }}>
      {parts.map((part, index) => {
        if (part.type === 'text') return part.text?.trim() ? <View key={`text:${index}`}>{render(part.text)}</View> : null
        if (part.type !== 'image') return null
        return <InlinePicture key={`image:${part.attachment_id ?? ''}:${index}`}
          status={part.status} target={part.attachment_id ? { id: part.attachment_id, version: part.version } : undefined} />
      })}
      {!!parts.length && !parts.some(part => part.type === 'image' || part.type === 'text') && (
        <Text style={{ color: c.muted }}>消息内容暂不可显示</Text>
      )}
    </View>
  )
}

const styles = StyleSheet.create({
  inline: { alignItems: 'flex-start' },
  thumb: { width: 148, height: 98, borderRadius: 8, borderWidth: StyleSheet.hairlineWidth, alignItems: 'center', justifyContent: 'center', overflow: 'hidden' },
  image: { width: '100%', height: '100%' },
})
