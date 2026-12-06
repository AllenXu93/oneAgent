import { useState } from 'react'
import { Pressable, Text } from 'react-native'
import * as Clipboard from 'expo-clipboard'
import { useTheme } from '@/lib/theme'

export function CopyText({ text, label }: { text: string; label: string }) {
  const { c } = useTheme()
  const [result, setResult] = useState<{ text: string; copied: boolean }>()
  if (!text) return null
  async function copy() {
    try {
      setResult({ text, copied: await Clipboard.setStringAsync(text) })
    } catch {
      setResult({ text, copied: false })
    }
  }
  const visible = result?.text === text ? result.copied ? '已复制' : '复制失败，重试' : label
  return (
    <Pressable accessibilityRole="button" accessibilityLabel={label} hitSlop={6}
      onPress={() => void copy()} style={{ alignSelf: 'flex-end', paddingHorizontal: 6, paddingVertical: 4 }}>
      <Text accessibilityLiveRegion="polite" style={{ color: c.muted, fontSize: 11 }}>{visible}</Text>
    </Pressable>
  )
}
