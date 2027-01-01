import { useState } from 'react'
import { Pressable, StyleSheet, Text, View } from 'react-native'
import { ChevronDown, ChevronUp } from 'lucide-react-native'

import { pagerButtonsHeight, pagerTickHeight, pagerTickLimit, turnAtPosition } from '@/lib/conversationPaging'
import { useTheme } from '@/lib/theme'

interface Props {
  height: number
  count: number
  first: number
  canGoUp: boolean
  canGoDown: boolean
  onPage: (direction: -1 | 1) => void
  onTurn: (index: number) => void
  onPreviousInput: () => void
  onLatest: () => void
}

export function ConversationPager({ height, count, first, canGoUp, canGoDown, onPage, onTurn, onPreviousInput, onLatest }: Props) {
  const { c } = useTheme()
  const [preview, setPreview] = useState<number | null>(null)
  const ticks = Math.min(count, pagerTickLimit)
  const railHeight = Math.min(height - pagerButtonsHeight, Math.max(56, ticks * pagerTickHeight))
  const current = Math.min(first, count - 1)
  const selected = Math.min(preview ?? current, count - 1)

  function button(direction: -1 | 1) {
    const up = direction === -1
    const enabled = up ? canGoUp : canGoDown
    const Icon = up ? ChevronUp : ChevronDown
    return (
      <Pressable
        accessibilityRole="button"
        accessibilityLabel={up ? '向上翻一屏' : '向下翻一屏'}
        accessibilityHint={up ? '长按跳到上一条我发的消息' : '长按回到最新'}
        accessibilityState={{ disabled: !enabled }}
        disabled={!enabled}
        onPress={() => onPage(direction)}
        onLongPress={up ? onPreviousInput : onLatest}
        style={styles.button}
      >
        {({ pressed }) => (
          <View style={[styles.face, { backgroundColor: pressed ? c.pressed : c.surface, borderColor: c.border, opacity: enabled ? 1 : 0.4 }]}>
            <Icon size={17} color={c.text} strokeWidth={1.8} />
          </View>
        )}
      </Pressable>
    )
  }

  return (
    <View style={styles.pager}>
      {button(-1)}
      {count >= 4 && railHeight >= 48 ? (
        <View
          accessible
          accessibilityRole="adjustable"
          accessibilityLabel="按对话轮次跳转"
          accessibilityValue={{ min: 1, now: current + 1, max: count }}
          accessibilityActions={[{ name: 'increment' }, { name: 'decrement' }]}
          onAccessibilityAction={({ nativeEvent }) => {
            const next = current + (nativeEvent.actionName === 'increment' ? 1 : -1)
            if (next >= 0 && next < count) onTurn(next)
          }}
          style={[styles.rail, { height: railHeight }]}
          onStartShouldSetResponder={() => true}
          onResponderGrant={event => setPreview(turnAtPosition(event.nativeEvent.locationY, railHeight, count))}
          onResponderMove={event => setPreview(turnAtPosition(event.nativeEvent.locationY, railHeight, count))}
          onResponderRelease={event => {
            setPreview(null)
            onTurn(turnAtPosition(event.nativeEvent.locationY, railHeight, count))
          }}
          onResponderTerminate={() => setPreview(null)}
        >
          {Array.from({ length: ticks }, (_, index) => {
            const active = index === Math.floor(selected * ticks / count)
            return <View key={index} pointerEvents="none" style={[styles.tick, {
              width: active ? 17 : 9, backgroundColor: active ? c.text : c.muted, opacity: active ? 1 : 0.38,
            }]} />
          })}
          {preview !== null ? (
            <View pointerEvents="none" style={[styles.preview, {
              backgroundColor: c.accent, top: (selected / (count - 1)) * (railHeight - 28),
            }]}>
              <Text style={{ color: c.accentText, fontSize: 12 }}>{selected + 1} / {count}</Text>
            </View>
          ) : null}
        </View>
      ) : null}
      {button(1)}
    </View>
  )
}

const styles = StyleSheet.create({
  pager: { position: 'absolute', right: 0, bottom: 8, alignItems: 'center' },
  button: { width: 44, height: 44, alignItems: 'center', justifyContent: 'center' },
  face: {
    width: 30, height: 30, borderRadius: 15, borderWidth: StyleSheet.hairlineWidth,
    alignItems: 'center', justifyContent: 'center',
  },
  rail: { width: 44, cursor: 'pointer', paddingVertical: 8, alignItems: 'center', justifyContent: 'space-around' },
  tick: { height: 2, borderRadius: 1 },
  preview: { position: 'absolute', right: 40, minWidth: 74, alignItems: 'center', padding: 7, borderRadius: 14 },
})
