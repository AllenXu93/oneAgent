import { useState } from 'react'
import { ActivityIndicator, Pressable, StyleSheet, Text, TextInput, View } from 'react-native'
import { ArrowUp, Check, ChevronDown, Square, Zap } from 'lucide-react-native'

import { useTheme } from '@/lib/theme'
import type { DraftImage } from '@/lib/imageDrafts'
import { AddImages, DraftImages } from './DraftImages'

interface ComposerProps {
  sending: boolean
  canQueue: boolean
  error: string
  /** A quiet outcome line, such as where a steered message ended up. */
  notice?: string
  status?: string
  stopping?: boolean
  onStop?: () => void
  modelLabel?: string
  effortLabel?: string
  canFast?: boolean
  fastActive?: boolean
  inheritsSpeed?: boolean
  onToggleFast?: () => void
  onPickModel: () => void
  onPickEffort: () => void
  onSend: (text: string, queue: boolean, images: DraftImage[]) => Promise<boolean>
}

export function Composer({
  sending,
  canQueue,
  error,
  notice,
  status,
  stopping,
  onStop,
  modelLabel,
  effortLabel,
  canFast,
  fastActive,
  inheritsSpeed,
  onToggleFast,
  onPickModel,
  onPickEffort,
  onSend,
}: ComposerProps) {
  const { c } = useTheme()
  const [text, setText] = useState('')
  const [queue, setQueue] = useState(false)
  const [images, setImages] = useState<DraftImage[]>([])
  const [imageError, setImageError] = useState('')

  const ready = (text.trim().length > 0 || images.length > 0) && !sending

  async function submit() {
    if (!ready) return
    const value = text.trim()
    setImageError('')
    const ok = await onSend(value, queue, images)
    if (ok) {
      setText('')
      setImages([])
    }
  }

  return (
    <View style={[styles.wrap, { backgroundColor: c.canvas, borderTopColor: c.border }]}>
      {imageError || error ? <Text style={[styles.error, { color: c.danger }]}>{imageError || error}</Text> : null}
      {!imageError && !error && notice ? (
        <Text style={[styles.error, { color: c.muted }]}>{notice}</Text>
      ) : null}
      {status ? <Text accessibilityLiveRegion="polite" style={[styles.footText, { color: c.muted }]}>{status}</Text> : null}
      <DraftImages images={images} onRemove={sending ? undefined : index => setImages(current => current.filter((_, i) => i !== index))} />
      <View style={styles.box}>
        <AddImages images={images} disabled={sending} onChange={added => { setImageError(''); setImages(previous => [...previous, ...added]) }} onError={setImageError} />
        <TextInput
          value={text}
          onChangeText={setText}
          placeholder="发消息给 agent…"
          placeholderTextColor={c.muted}
          multiline
          editable={!sending}
          scrollEnabled
          style={[
            styles.input,
            { color: c.text, backgroundColor: c.input, borderColor: c.border },
          ]}
        />
        {onStop && (
          <Pressable accessibilityRole="button" accessibilityLabel="停止本轮" accessibilityState={{ busy: stopping }}
            onPress={onStop} disabled={stopping} hitSlop={4}
            style={[styles.send, { backgroundColor: c.sidebar }]}
          >
            {stopping ? <ActivityIndicator size="small" color={c.muted} /> : <Square size={14} color={c.text} fill={c.text} />}
          </Pressable>
        )}
        {(ready || sending || !onStop) && <Pressable
          onPress={() => void submit()}
          disabled={!ready}
          accessibilityRole="button"
          accessibilityLabel="发送"
          style={[
            styles.send,
            { backgroundColor: ready ? c.accent : c.sidebar },
          ]}
        >
          {sending ? (
            <ActivityIndicator size="small" color={c.accentText} />
          ) : (
            <ArrowUp size={18} color={ready ? c.accentText : c.muted} strokeWidth={2.2} />
          )}
        </Pressable>}
      </View>
      {/* The model and effort pickers share the status line below the box:
          one compact row instead of a tools row plus a footer row. */}
      {modelLabel || effortLabel || canFast || canQueue ? (
        <View style={styles.foot}>
          <View style={styles.tools}>
            {modelLabel ? <ToolChip label={modelLabel} onPress={onPickModel} /> : null}
            {effortLabel ? <ToolChip label={effortLabel} onPress={onPickEffort} /> : null}
            {canFast && onToggleFast ? (
              <FastChip active={!!fastActive} inheritsSpeed={!!inheritsSpeed} onPress={onToggleFast} />
            ) : null}
          </View>
          <View style={styles.footEnd}>
            {canQueue && images.length ? (
              <Text style={[styles.footText, { color: c.muted }]}>图片将在下一轮发送</Text>
            ) : canQueue ? (
              <Pressable
                onPress={() => setQueue((value) => !value)}
                style={styles.queue}
                accessibilityRole="checkbox"
                accessibilityState={{ checked: queue }}
              >
                <View
                  style={[
                    styles.check,
                    {
                      borderColor: queue ? c.accent : c.border,
                      backgroundColor: queue ? c.accent : 'transparent',
                    },
                  ]}
                >
                  {queue ? <Check size={11} color={c.accentText} strokeWidth={3} /> : null}
                </View>
                <Text style={[styles.footText, { color: c.muted }]}>排队发送</Text>
              </Pressable>
            ) : null}
          </View>
        </View>
      ) : null}
    </View>
  )
}

function ToolChip({ label, onPress }: { label: string; onPress: () => void }) {
  const { c } = useTheme()
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      style={({ pressed }) => [
        styles.tool,
        { backgroundColor: pressed ? c.hover : c.sidebar, borderColor: c.border },
      ]}
    >
      <Text style={[styles.toolText, { color: c.text }]} numberOfLines={1}>
        {label}
      </Text>
      <ChevronDown size={12} color={c.muted} strokeWidth={1.8} />
    </Pressable>
  )
}

function FastChip({ active, inheritsSpeed, onPress }: { active: boolean; inheritsSpeed: boolean; onPress: () => void }) {
  const { c, scheme } = useTheme()
  const activeBg = scheme === 'dark' ? 'rgba(255,160,44,0.16)' : 'rgba(229,138,18,0.12)'
  const activeBorder = scheme === 'dark' ? 'rgba(255,160,44,0.52)' : 'rgba(229,138,18,0.48)'
  const activeText = scheme === 'dark' ? c.warning : '#B86506'
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      accessibilityLabel="Fast 模式"
      accessibilityHint={inheritsSpeed ? "当前跟随 Codex CLI，点击指定 Fast" : undefined}
      accessibilityState={{ selected: active }}
      style={({ pressed }) => [
        styles.tool,
        {
          backgroundColor: active ? activeBg : pressed ? c.hover : c.sidebar,
          borderColor: active ? activeBorder : c.border,
        },
      ]}
    >
      <Zap
        size={12}
        color={active ? activeText : c.muted}
        fill={active ? activeText : 'none'}
        strokeWidth={2}
      />
      <Text
        style={[
          styles.toolText,
          { color: active ? activeText : c.muted, fontWeight: active ? '600' : '500' },
        ]}
        numberOfLines={1}
      >
        Fast
      </Text>
    </Pressable>
  )
}

const styles = StyleSheet.create({
  wrap: {
    borderTopWidth: StyleSheet.hairlineWidth,
    paddingHorizontal: 12,
    paddingTop: 8,
    paddingBottom: 6,
    gap: 6,
  },
  error: {
    fontSize: 12,
    lineHeight: 17,
  },
  tools: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    flexShrink: 1,
  },
  tool: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    minWidth: 44,
    minHeight: 44,
    maxWidth: 230,
    paddingHorizontal: 9,
    paddingVertical: 4,
    borderRadius: 12,
    borderWidth: StyleSheet.hairlineWidth,
  },
  toolText: {
    fontSize: 11,
    flexShrink: 1,
  },
  box: {
    flexDirection: 'row',
    alignItems: 'flex-end',
    gap: 8,
  },
  input: {
    flex: 1,
    minHeight: 40,
    maxHeight: 132,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 12,
    paddingHorizontal: 12,
    paddingTop: 10,
    paddingBottom: 10,
    fontSize: 15,
    lineHeight: 21,
  },
  send: {
    width: 44,
    height: 44,
    borderRadius: 22,
    alignItems: 'center',
    justifyContent: 'center',
    marginBottom: 2,
  },
  foot: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    flexWrap: 'wrap',
    gap: 8,
    minHeight: 18,
  },
  footEnd: {
    flexDirection: 'row',
    alignItems: 'center',
    marginLeft: 'auto',
  },
  queue: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    // The whole row is the checkbox; 44pt keeps it a comfortable target.
    minHeight: 44,
  },
  check: {
    width: 15,
    height: 15,
    borderRadius: 4,
    borderWidth: 1,
    alignItems: 'center',
    justifyContent: 'center',
  },
  footText: {
    fontSize: 11,
  },
})
