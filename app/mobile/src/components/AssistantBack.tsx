import { useCallback, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Animated, BackHandler, Keyboard, PanResponder, useWindowDimensions } from 'react-native'
import { useFocusEffect } from 'expo-router'

import { startsBackSwipe, finishesBackSwipe } from '@/lib/assistantPresentation'
import { useTheme } from '@/lib/theme'

// The assistant tab swaps its own screens inside the home route. Native
// navigation handles the root of a standalone route, never both at once.
export function AssistantBack({ children, back, screen }: {
  children: ReactNode; back?: () => void; screen: string
}) {
  const { width } = useWindowDimensions()
  const { reduceMotion, c } = useTheme()
  const [offset] = useState(() => new Animated.Value(0))
  const latest = useRef(back)
  useLayoutEffect(() => { latest.current = back }, [back])
  useLayoutEffect(() => {
    offset.setValue(0)
    return () => offset.stopAnimation()
  }, [offset, screen])
  useFocusEffect(useCallback(() => {
    const subscription = BackHandler.addEventListener('hardwareBackPress', () => {
      if (!latest.current) return false
      Keyboard.dismiss()
      latest.current()
      return true
    })
    return () => subscription.remove()
  }, []))
  const responder = useMemo(() => {
    function reset() {
      if (reduceMotion) offset.setValue(0)
      else Animated.spring(offset, { toValue: 0, useNativeDriver: true, overshootClamping: true }).start()
    }
    // PanResponder reads the current screen callback only on touch.
    // eslint-disable-next-line react-hooks/refs
    return PanResponder.create({
      onMoveShouldSetPanResponderCapture: (_, g) => !!latest.current && startsBackSwipe(g.x0, g.dx, g.dy, g.numberActiveTouches),
      onPanResponderGrant: () => offset.stopAnimation(),
      onPanResponderMove: (_, g) => { if (!reduceMotion) offset.setValue(Math.max(0, g.dx)) },
      onPanResponderRelease: (_, g) => {
        if (!latest.current || !finishesBackSwipe(g.dx, g.dy, g.vx, width)) return reset()
        Keyboard.dismiss()
        offset.setValue(0)
        latest.current()
      },
      onPanResponderTerminate: reset,
    })
  }, [offset, reduceMotion, width])
  return (
    <Animated.View {...responder.panHandlers} style={{ flex: 1, backgroundColor: c.canvas, transform: [{ translateX: offset }] }}>
      {children}
    </Animated.View>
  )
}
