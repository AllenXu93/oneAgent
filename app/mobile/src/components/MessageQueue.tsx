import { useState } from 'react'
import { Pressable, ScrollView, StyleSheet, Text, View } from 'react-native'
import { ChevronUp } from 'lucide-react-native'

import type { Queued } from '@/lib/echoes'
import { useTheme } from '@/lib/theme'
import { Sheet } from './Sheet'

function description(item: Queued) {
  return [item.images.length ? `${item.images.length} 张图片` : item.missingImages ? '含图片' : '', item.text].filter(Boolean).join(' · ') || '无文字预览'
}

// Keep the transcript's available height independent of the number of pending turns.
export function MessageQueue({ items, sending, onSteer, onRemove }: {
  items: Queued[]
  sending: boolean
  onSteer: (item: Queued) => void
  onRemove: (item: Queued) => void
}) {
  const { c } = useTheme()
  const [open, setOpen] = useState(false)
  if (!items.length) return null
  const title = `已排队 ${items.length} 条`

  function act(item: Queued, action: (item: Queued) => void) {
    setOpen(false)
    action(item)
  }

  return (
    <>
      <Pressable accessibilityRole="button" accessibilityHint="查看或管理排队消息" onPress={() => setOpen(true)}
        style={({ pressed }) => [styles.summary, { backgroundColor: pressed ? c.hover : c.sidebar }]}>
        <Text style={[styles.label, { color: c.text }]}>{title}</Text>
        <Text style={[styles.preview, { color: c.muted }]} numberOfLines={1}>{description(items[0])}</Text>
        <ChevronUp size={16} color={c.muted} />
      </Pressable>
      <Sheet visible={open} title={title} onClose={() => setOpen(false)}>
        <ScrollView keyboardShouldPersistTaps="handled">
          {open && items.map((item, index) => (
            <View key={item.turnID} style={[styles.item, { borderBottomColor: c.border }]}>
              <Text style={[styles.text, { color: c.text }]}>{index + 1}. {description(item)}</Text>
              <View style={styles.actions}>
                {item.steerable ? (
                  <Pressable onPress={() => act(item, onSteer)} disabled={sending} style={styles.button}
                    accessibilityRole="button" accessibilityLabel={`将第 ${index + 1} 条消息转入当前回合`}>
                    <Text style={[styles.label, { color: c.accent }]}>转入当前</Text>
                  </Pressable>
                ) : (
                  <Text style={[styles.label, { color: c.muted }]}>需单独一轮</Text>
                )}
                <Pressable onPress={() => act(item, onRemove)} disabled={sending} style={styles.button}
                  accessibilityRole="button" accessibilityLabel={`撤回第 ${index + 1} 条排队消息`}>
                  <Text style={[styles.label, { color: c.accent }]}>撤回编辑</Text>
                </Pressable>
              </View>
            </View>
          ))}
        </ScrollView>
      </Sheet>
    </>
  )
}

const styles = StyleSheet.create({
  summary: {
    marginHorizontal: 12, paddingHorizontal: 12, minHeight: 44, borderRadius: 12,
    flexDirection: 'row', alignItems: 'center', gap: 10,
  },
  preview: { flex: 1, fontSize: 14 },
  label: { fontSize: 14, fontWeight: '500' },
  item: { paddingHorizontal: 18, paddingTop: 12, borderBottomWidth: StyleSheet.hairlineWidth },
  text: { fontSize: 15, lineHeight: 22 },
  actions: { flexDirection: 'row', flexWrap: 'wrap', alignItems: 'center', justifyContent: 'space-between', gap: 12 },
  button: { minHeight: 44, minWidth: 44, alignItems: 'center', justifyContent: 'center' },
})
