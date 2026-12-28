import { useRef, useState } from 'react'
import { ActivityIndicator, Pressable, StyleSheet, Text, TextInput, View } from 'react-native'
import { ArrowUp, Check, ChevronDown, Square, Zap } from 'lucide-react-native'

import { composerDraft, saveComposerDraft } from '@/lib/composerDrafts'
import { useTheme } from '@/lib/theme'
import type { DraftImage } from '@/lib/imageDrafts'
import { AddImages, DraftImages } from './DraftImages'

interface ComposerProps {
  connection: () => boolean
  session: string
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
  fast?: 'inherited' | 'priority' | 'default'
  onPickSettings: () => void
  onSend: (text: string, queue: boolean, images: DraftImage[]) => Promise<boolean>
}

export function Composer({
  connection, session,
  sending,
  canQueue,
  error,
  notice,
  status,
  stopping,
  onStop,
  modelLabel,
  effortLabel,
  fast,
  onPickSettings,
  onSend,
}: ComposerProps) {
  const { c } = useTheme()
  const [draft, setDraft] = useState(() => composerDraft(connection, session))
  const current = useRef(draft)
  const { text, images } = draft
  const [queue, setQueue] = useState(false)
  const [imageError, setImageError] = useState('')

  function edit(change: Partial<typeof draft>) {
    current.current = { ...current.current, ...change }
    saveComposerDraft(connection, session, current.current)
    setDraft(current.current)
  }

  const ready = (text.trim().length > 0 || images.length > 0) && !sending

  async function submit() {
    if (!ready) return
    const value = text.trim()
    setImageError('')
    const ok = await onSend(value, queue, images)
    if (ok) {
      edit({ text: '', images: [] })
    }
  }

  const settings = [modelLabel, effortLabel].filter(Boolean).join(' · ') || (fast ? 'Fast' : '')
  const message = imageError || error || status || notice
  const withImages = canQueue && images.length > 0
  const sendLabel = canQueue && (queue || withImages) ? '排队发送' : '发送'

  return (
    <View style={styles.wrap}>
      {message ? (
        <Text accessibilityLiveRegion="polite" style={[styles.note, { color: imageError || error ? c.danger : c.muted }]}>
          {message}
        </Text>
      ) : null}
      <View style={[styles.box, { backgroundColor: c.input, borderColor: c.border }]}>
        <DraftImages images={images} onRemove={sending ? undefined : index => edit({ images: images.filter((_, i) => i !== index) })} />
        <View style={styles.row}>
          <TextInput
            value={text}
            onChangeText={value => edit({ text: value })}
            accessibilityLabel="消息"
            placeholder="发消息给 agent…"
            placeholderTextColor={c.muted}
            multiline
            editable={!sending}
            scrollEnabled
            style={[styles.input, { color: c.text }]}
          />
          {onStop ? (
            <Pressable accessibilityRole="button" accessibilityLabel="停止本轮"
              accessibilityState={{ busy: stopping, disabled: stopping }}
              onPress={onStop} disabled={stopping}
              style={({ pressed }) => [styles.stop, { backgroundColor: pressed ? c.hover : c.sidebar }]}>
              {stopping ? <ActivityIndicator size="small" color={c.muted} /> : (
                <>
                  <Square size={12} color={c.text} fill={c.text} />
                  <Text style={[styles.label, { color: c.text }]}>停止</Text>
                </>
              )}
            </Pressable>
          ) : null}
        </View>
        {withImages ? <Text style={[styles.note, { color: c.muted }]}>图片将在下一轮发送</Text> : null}
        <View style={styles.row}>
          <AddImages images={images} disabled={sending}
            onChange={added => { setImageError(''); edit({ images: [...current.current.images, ...added] }) }}
            onError={setImageError} />
          <View style={styles.options}>
            {settings ? (
              <Pressable
                accessibilityRole="button"
                accessibilityLabel={['生成设置', modelLabel, effortLabel && `思考等级 ${effortLabel}`, fast && (fast === 'inherited' ? '速度跟随 CLI' : fast === 'priority' ? 'Fast 已开启' : '标准速度')].filter(Boolean).join('，')}
                onPress={onPickSettings}
                disabled={sending}
                style={({ pressed }) => [styles.settings, { backgroundColor: pressed ? c.hover : 'transparent' }]}>
                {fast === 'priority' ? <Zap size={14} color={c.warning} fill={c.warning} /> : null}
                <Text style={[styles.label, { color: c.text }]} numberOfLines={1}>{settings}</Text>
                <ChevronDown size={15} color={c.muted} />
              </Pressable>
            ) : null}
          </View>
          {canQueue && !withImages ? (
            <Pressable
              onPress={() => setQueue(value => !value)}
              disabled={sending}
              style={styles.queue}
              accessibilityRole="checkbox"
              accessibilityLabel="排队发送"
              accessibilityState={{ checked: queue, disabled: sending }}>
              <View style={[styles.check, { borderColor: queue ? c.accent : c.muted, backgroundColor: queue ? c.accent : 'transparent' }]}>
                {queue ? <Check size={12} color={c.accentText} strokeWidth={3} /> : null}
              </View>
              <Text style={[styles.label, { color: queue ? c.text : c.muted }]}>排队</Text>
            </Pressable>
          ) : null}
          <Pressable
            onPress={() => void submit()}
            disabled={!ready}
            accessibilityRole="button"
            accessibilityLabel={sendLabel}
            accessibilityState={{ disabled: !ready, busy: sending }}
            style={({ pressed }) => [
              styles.send,
              { backgroundColor: ready || sending ? c.accent : c.sidebar, opacity: pressed ? 0.8 : 1 },
            ]}>
            {sending ? <ActivityIndicator size="small" color={c.accentText} /> : (
              <ArrowUp size={21} color={ready ? c.accentText : c.muted} strokeWidth={2.2} />
            )}
          </Pressable>
        </View>
      </View>
    </View>
  )
}

const styles = StyleSheet.create({
  wrap: { paddingHorizontal: 12, paddingVertical: 6, gap: 6 },
  box: { padding: 6, borderRadius: 20, borderWidth: 1 },
  note: { fontSize: 13, lineHeight: 19, paddingHorizontal: 8, paddingBottom: 3 },
  row: { flexDirection: 'row', alignItems: 'center', gap: 6 },
  input: {
    flex: 1,
    minHeight: 44,
    maxHeight: 120,
    paddingHorizontal: 8,
    paddingTop: 10,
    paddingBottom: 10,
    fontSize: 16,
    lineHeight: 22,
  },
  stop: {
    flexDirection: 'row', gap: 6, alignItems: 'center', justifyContent: 'center',
    minHeight: 44, minWidth: 68, paddingHorizontal: 10, borderRadius: 22,
  },
  options: { flex: 1, alignItems: 'flex-start' },
  settings: {
    flexDirection: 'row', alignItems: 'center', gap: 4, paddingHorizontal: 4,
    minWidth: 44, maxWidth: '100%', minHeight: 44, borderRadius: 10,
  },
  label: { fontSize: 14, fontWeight: '500', flexShrink: 1 },
  queue: { flexDirection: 'row', alignItems: 'center', gap: 6, minHeight: 44, paddingHorizontal: 6 },
  check: { width: 17, height: 17, borderRadius: 5, borderWidth: 1, alignItems: 'center', justifyContent: 'center' },
  send: { width: 44, height: 44, borderRadius: 22, alignItems: 'center', justifyContent: 'center' },
})
