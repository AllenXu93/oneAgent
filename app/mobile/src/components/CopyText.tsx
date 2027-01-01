import { useState } from 'react'
import { AccessibilityInfo, Modal, Platform, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native'
import * as Clipboard from 'expo-clipboard'
import { Check, Copy } from 'lucide-react-native'
import { useTheme } from '@/lib/theme'

const copiedLabel = '已复制'
const failedLabel = '复制失败，重试'

export function CopyText({ text, label }: { text: string; label: string }) {
  const { c } = useTheme()
  const [result, setResult] = useState<{ text: string; copied: boolean }>()
  if (!text) return null
  async function copy() {
    let copied = false
    try {
      copied = await Clipboard.setStringAsync(text)
    } catch {
      // A rejected clipboard write uses the same feedback as a false result.
    }
    setResult({ text, copied })
    if (Platform.OS === 'ios') {
      AccessibilityInfo.announceForAccessibility(copied ? copiedLabel : failedLabel)
    }
  }
  const current = result?.text === text ? result : undefined
  const visible = current ? (current.copied ? copiedLabel : failedLabel) : label
  const color = current ? (current.copied ? c.success : c.danger) : c.muted
  const Icon = current?.copied ? Check : Copy
  return (
    <Pressable
      accessibilityRole="button"
      accessibilityLabel={current ? `${label}，${visible}` : label}
      onPress={() => void copy()}
      style={({ pressed }) => [styles.button, pressed && { backgroundColor: c.pressed }]}
    >
      <Icon size={15} color={color} strokeWidth={1.8} />
      <Text accessibilityLiveRegion="polite" style={[styles.label, { color }]}>{visible}</Text>
    </Pressable>
  )
}

// One native text node lets selection span paragraphs, code and links.
export function MessageActions({ text, label }: { text: string; label: string }) {
  const { c, display } = useTheme()
  const [selected, setSelected] = useState('')
  if (!text) return null
  return <>
    <CopyText text={text} label={label} />
    <Pressable accessibilityRole="button" style={styles.button} onPress={() => setSelected(text)}>
      <Text style={[styles.label, { color: c.muted }]}>选择文本</Text>
    </Pressable>
    {!!selected && <Modal presentationStyle="pageSheet" animationType="slide" onRequestClose={() => setSelected('')}>
      <View style={{ flex: 1, paddingHorizontal: 16, paddingVertical: 24, backgroundColor: c.canvas }}>
        <View style={{ flexDirection: 'row', justifyContent: 'space-between' }}>
          <CopyText text={selected} label="复制全部" />
          <Pressable accessibilityRole="button" style={styles.button} onPress={() => setSelected('')}>
            <Text style={{ color: c.accent }}>完成</Text>
          </Pressable>
        </View>
        <ScrollView><Text selectable style={{ color: c.text, fontSize: display.size, lineHeight: Math.round(display.size * 1.5) }}>{selected}</Text></ScrollView>
      </View>
    </Modal>}
  </>
}

const styles = StyleSheet.create({
  button: {
    minWidth: 44,
    minHeight: 44,
    maxWidth: '100%',
    borderRadius: 8,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 5,
    paddingHorizontal: 8,
    paddingVertical: 5,
  },
  label: { flexShrink: 1, fontSize: 12 },
})
