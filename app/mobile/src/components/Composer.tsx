import { useRef, useState } from 'react'
import { ActivityIndicator, Pressable, StyleSheet, Text, TextInput, View } from 'react-native'
import { ArrowUp, Brain, ListEnd, ChevronDown, Square, Zap } from 'lucide-react-native'

import { composerDraft, saveComposerDraft } from '@/lib/composerDrafts'
import { useTheme } from '@/lib/theme'
import type { DraftImage } from '@/lib/imageDrafts'
import type { ModelPicker } from './ModelEffortSheets'
import { AddImages, DraftImages } from './DraftImages'

interface ComposerProps {
  connection: () => boolean
  /** New conversations keep their draft in this mounted composer only. */
  session?: string
  starting?: boolean
  posting?: boolean
  sending: boolean
  canQueue: boolean
  error: string
  /** A quiet outcome line, such as where a steered message ended up. */
  notice?: string
  stopDisabled?: boolean
  queueOnly?: boolean
  canSteerImages?: boolean
  stopping?: boolean
  onStop?: () => void
  modelLabel?: string
  effortLabel?: string
  fast?: 'inherited' | 'priority' | 'default'
  onPickSettings: (target: NonNullable<ModelPicker>) => void
  onSend: (text: string, queue: boolean, images: DraftImage[], onDispatch: () => void) => Promise<boolean>
}

export function Composer({
  connection, session, starting, posting,
  sending,
  canQueue,
  error,
  notice,
  stopDisabled,
  queueOnly,
  canSteerImages,
  stopping,
  onStop,
  modelLabel,
  effortLabel,
  fast,
  onPickSettings,
  onSend,
}: ComposerProps) {
  const { c, display } = useTheme()
  const [focused, setFocused] = useState(false)
  const [draft, setDraft] = useState(() => session ? composerDraft(connection, session) : { text: '', images: [] as DraftImage[] })
  const current = useRef(draft)
  // Leave the original draft mounted for a rejected launch. Its content is
  // already visible in the first message while the machine starts.
  const { text, images } = starting ? { text: '', images: [] } : draft
  const [queue, setQueue] = useState(false)
  if (!canQueue && queue) setQueue(false)
  const [imageError, setImageError] = useState('')

  function edit(change: Partial<typeof draft>) {
    current.current = { ...current.current, ...change }
    if (session) saveComposerDraft(connection, session, current.current)
    setDraft(current.current)
  }

  const showBusy = sending && !starting && !posting
  const ready = (text.trim().length > 0 || images.length > 0) && !sending

  async function submit() {
    if (!ready) return
    const value = text.trim()
    setImageError('')
    // Only clear after validation. A receipt belongs to this message and
    // must never clear the next draft typed while the request was in flight.
    const clear = () => { setQueue(false); edit({ text: '', images: [] }) }
    const ok = await onSend(value, queued, images, clear)
    if (ok && !session) clear()
  }

  const separate = !starting && session === undefined && !!modelLabel
  const speedLabel = fast === 'inherited' ? '速度跟随 CLI' : fast === 'priority' ? 'Fast 已开启' : '标准速度'
  const settings = separate ? modelLabel : [modelLabel, effortLabel].filter(Boolean).join(' · ') || (fast ? 'Fast' : '')
  const mustQueue = queueOnly || (images.length > 0 && canSteerImages === false)
  const queued = canQueue && (queue || mustQueue)
  const sendLabel = queued ? '排队发送' : canQueue ? '插话' : '发送'
  const message = imageError || error || notice

  return (
    <View style={styles.wrap}>
      {message ? (
        <Text accessibilityLiveRegion="polite" style={[styles.note, { color: imageError || error ? c.danger : c.muted }]}>
          {message}
        </Text>
      ) : null}
      <View style={[styles.box, { backgroundColor: c.input, borderColor: focused ? c.accent : c.border }]}>
        <DraftImages images={images} onRemove={sending ? undefined : index => edit({ images: images.filter((_, i) => i !== index) })} />
        <View style={styles.row}>
          <TextInput
            value={text}
            onChangeText={value => edit({ text: value })}
            accessibilityLabel="消息"
            onFocus={() => setFocused(true)}
            onBlur={() => setFocused(false)}
            placeholder={queued ? '下一轮要做什么？' : '发消息给 Agent…'}
            placeholderTextColor={c.muted}
            multiline
            editable={!sending || !!posting}
            scrollEnabled
            style={[styles.input, { color: c.text, fontSize: Math.max(16, display?.size ?? 16) }]}
          />
          {onStop ? (
            <Pressable accessibilityRole="button" accessibilityLabel="停止本轮"
              accessibilityHint={stopDisabled ? '等待托管会话提供可停止的回合' : '停止当前回合并保留排队消息'}
              accessibilityState={{ busy: stopping, disabled: stopping || stopDisabled }}
              onPress={onStop} disabled={stopping || stopDisabled}
              style={({ pressed }) => [styles.stop, { backgroundColor: pressed ? c.hover : c.sidebar }]}>
              {stopping ? <ActivityIndicator size="small" color={c.muted} /> : (
                <>
                  <Square size={12} color={stopDisabled ? c.muted : c.danger} fill={stopDisabled ? c.muted : c.danger} />
                  <Text style={[styles.label, { color: stopDisabled ? c.muted : c.text }]}>停止</Text>
                </>
              )}
            </Pressable>
          ) : null}
        </View>
        <View style={styles.row}>
          <AddImages images={images} disabled={sending}
            onChange={added => { setImageError(''); edit({ images: [...current.current.images, ...added] }) }}
            onError={setImageError} />
          <View style={styles.options}>
            {settings ? (
              <Pressable
                accessibilityRole="button"
                accessibilityLabel={separate ? '选择模型，' + modelLabel :
                  ['生成设置', modelLabel, effortLabel && '思考等级 ' + effortLabel, fast && speedLabel].filter(Boolean).join('，')}
                onPress={() => onPickSettings(separate ? 'model' : 'settings')}
                disabled={sending}
                style={({ pressed }) => [styles.settings, { backgroundColor: pressed ? c.hover : 'transparent' }]}>
                {!separate && fast === 'priority' ? <Zap size={14} color={c.warning} fill={c.warning} /> : null}
                <Text style={[styles.label, { color: c.text }]} numberOfLines={1}>{settings}</Text>
                <View><ChevronDown size={15} color={c.muted} /></View>
              </Pressable>
            ) : null}
          </View>
          {separate ? (
            <Pressable accessibilityRole="button" accessibilityLabel={'思考等级，' + (effortLabel || '默认')}
              onPress={() => onPickSettings('effort')} disabled={sending}
              style={({ pressed }) => [styles.control, styles.effort, { backgroundColor: pressed ? c.hover : 'transparent' }]}>
              <View><Brain size={17} color={effortLabel ? c.accent : c.muted} /></View>
              <Text numberOfLines={1} style={[styles.label, { color: effortLabel ? c.accent : c.muted }]}>{effortLabel || '思考'}</Text>
            </Pressable>
          ) : null}
          {separate && fast ? (
            <Pressable accessibilityRole="button" accessibilityLabel={'速度模式，' + speedLabel}
              onPress={() => onPickSettings('speed')} disabled={sending}
              style={({ pressed }) => [styles.control, { backgroundColor: pressed ? c.hover : 'transparent' }]}>
              <Zap size={18} color={fast === 'priority' ? c.warning : c.muted}
                fill={fast === 'priority' ? c.warning : 'none'} />
            </Pressable>
          ) : null}
          {canQueue && !mustQueue ? (
            <Pressable
              onPress={() => setQueue(value => !value)}
              disabled={sending}
              style={styles.queue}
              accessibilityRole="switch"
              accessibilityLabel="排队发送"
              accessibilityHint="开启后，消息将在本轮结束后发送"
              accessibilityState={{ checked: queue, disabled: sending }}>
              <View style={[styles.queueChip, { backgroundColor: queue ? c.tint : c.hover }]}>
                <ListEnd size={15} color={queue ? c.accent : c.muted} />
                <Text style={[styles.label, { color: queue ? c.accent : c.muted }]}>{queue ? '排队' : '插话'}</Text>
              </View>
            </Pressable>
          ) : canQueue ? <Text style={[styles.label, { color: c.muted }]}>排队</Text> : null}
          <Pressable
            onPress={() => void submit()}
            disabled={!ready}
            accessibilityRole="button"
            accessibilityLabel={sendLabel}
            accessibilityState={{ disabled: !ready, busy: showBusy }}
            style={({ pressed }) => [
              styles.send,
              { backgroundColor: ready || showBusy ? c.accent : c.sidebar, opacity: pressed ? 0.8 : 1 },
            ]}>
            {showBusy ? <ActivityIndicator size="small" color={c.accentText} /> : (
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
  control: { flexDirection: 'row', gap: 4, minWidth: 44, minHeight: 44, borderRadius: 14, alignItems: 'center', justifyContent: 'center' },
  effort: { maxWidth: '23%' },
  options: { flex: 1, alignItems: 'flex-start' },
  settings: {
    flexDirection: 'row', alignItems: 'center', gap: 4, paddingHorizontal: 4,
    minWidth: 44, maxWidth: '100%', minHeight: 44, borderRadius: 10,
  },
  label: { fontSize: 14, fontWeight: '500', flexShrink: 1 },
  queue: { minHeight: 44, minWidth: 44, justifyContent: 'center' },
  queueChip: { flexDirection: 'row', alignItems: 'center', gap: 4, paddingHorizontal: 9, paddingVertical: 7, borderRadius: 16 },
  send: { width: 44, height: 44, borderRadius: 22, alignItems: 'center', justifyContent: 'center' },
})
