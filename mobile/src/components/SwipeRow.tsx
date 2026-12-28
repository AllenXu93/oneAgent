import { type ReactNode, useCallback, useEffect, useRef, useState } from 'react'
import { Animated, PanResponder, Pressable, StyleSheet, Text, View } from 'react-native'

import { useTheme } from '@/lib/theme'

// The row's actions sit behind it and are uncovered by a left swipe, the way
// the phone's own lists work. A gesture only starts the swipe when it is mostly
// horizontal, so the list still scrolls under a vertical drag, and a tap still
// opens the row.
const actionWidth = 78

export interface SwipeAction {
  key: string
  label: string
  icon: ReactNode
  background: string
  foreground: string
  onPress: () => void
}

export function SwipeRow({
  actions,
  open,
  onOpenChange,
  children,
}: {
  actions: SwipeAction[]
  /** Whether this row is the one left open; another row opening closes it. */
  open: boolean
  onOpenChange?: (open: boolean) => void
  children: ReactNode
}) {
  const { c } = useTheme()
  const total = actions.length * actionWidth
  const [translateX] = useState(() => new Animated.Value(0))
  const openRef = useRef(false)
  const startX = useRef(0)
  const [revealed, setRevealed] = useState(false)

  const notify = useRef(onOpenChange)
  useEffect(() => {
    notify.current = onOpenChange
  })

  const settle = useCallback(
    (next: number) => {
      const isOpen = next !== 0
      openRef.current = isOpen
      setRevealed(isOpen)
      notify.current?.(isOpen)
      Animated.spring(translateX, {
        toValue: next,
        useNativeDriver: true,
        speed: 22,
        bounciness: 0,
      }).start()
    },
    [translateX],
  )

  // A long press can also open a row. The parent closes every other row.
  useEffect(() => {
    if (open !== openRef.current) {
      openRef.current = open
      setRevealed(open)
      Animated.spring(translateX, {
        toValue: open ? -total : 0,
        useNativeDriver: true,
        speed: 22,
        bounciness: 0,
      }).start()
    }
  }, [open, total, translateX])

  // The handlers below run on touch, never while rendering; the rule cannot
  // see that once they are handed to PanResponder.
  // eslint-disable-next-line react-hooks/refs
  const [responder] = useState(() =>
    PanResponder.create({
      onMoveShouldSetPanResponderCapture: (_, g) =>
        Math.abs(g.dx) > 8 && Math.abs(g.dx) > Math.abs(g.dy) * 1.4,
      onPanResponderGrant: () => {
        startX.current = openRef.current ? -total : 0
        translateX.stopAnimation()
      },
      onPanResponderMove: (_, g) => {
        translateX.setValue(Math.min(0, Math.max(-total, startX.current + g.dx)))
      },
      onPanResponderRelease: (_, g) => {
        const x = startX.current + g.dx
        const shouldOpen = x < -total / 2 || (g.vx < -0.35 && x < -12)
        settle(shouldOpen ? -total : 0)
      },
      onPanResponderTerminate: () => settle(openRef.current ? -total : 0),
      // Keeping the gesture is what lets the row slide instead of the list.
      onPanResponderTerminationRequest: () => false,
    }),
  )

  return (
    <View style={styles.wrap} {...responder.panHandlers}>
      <View pointerEvents={revealed ? 'auto' : 'none'} style={[styles.actions, { width: total }]}
        accessibilityElementsHidden={!revealed}
        importantForAccessibility={revealed ? 'auto' : 'no-hide-descendants'}>
        {actions.map((action) => (
          <Pressable
            key={action.key}
            disabled={!revealed}
            focusable={revealed}
            onPress={() => {
              settle(0)
              action.onPress()
            }}
            accessibilityRole="button"
            accessibilityLabel={action.label}
            style={({ pressed }) => [
              styles.action,
              { backgroundColor: action.background, opacity: pressed ? 0.86 : 1 },
            ]}
          >
            {action.icon}
            <Text style={[styles.actionLabel, { color: action.foreground }]} numberOfLines={1}>
              {action.label}
            </Text>
          </Pressable>
        ))}
      </View>
      <Animated.View
        style={{ backgroundColor: c.sidebar, transform: [{ translateX }] }}
      >
        <View accessibilityElementsHidden={revealed} importantForAccessibility={revealed ? 'no-hide-descendants' : 'auto'}>
          {children}
        </View>
        {revealed ? (
          <Pressable
            style={StyleSheet.absoluteFill}
            onPress={() => settle(0)}
            accessibilityRole="button"
            accessibilityLabel="收起操作"
          />
        ) : null}
      </Animated.View>
    </View>
  )
}

const styles = StyleSheet.create({
  wrap: {
    overflow: 'hidden',
  },
  actions: {
    position: 'absolute',
    top: 0,
    right: 0,
    bottom: 0,
    flexDirection: 'row',
  },
  action: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    gap: 3,
  },
  actionLabel: {
    fontSize: 11,
  },
})
