import { useLayoutEffect, useState } from 'react'
import { Animated, Easing, Platform } from 'react-native'

// Animate presentation only. Navigation, dismissal and connection cleanup
// must not depend on an animation callback or a fixed delay.
export function usePopupEntry(visible: boolean, reduceMotion: boolean, offset: number, page?: string | number) {
  const [progress] = useState(() => new Animated.Value(0))
  useLayoutEffect(() => {
    if (!visible || reduceMotion) return
    progress.setValue(0)
    const entry = Animated.timing(progress, {
      toValue: 1, duration: 220, easing: Easing.out(Easing.cubic),
      useNativeDriver: Platform.OS !== 'web', isInteraction: false,
    })
    entry.start()
    return () => entry.stop()
  }, [visible, reduceMotion, progress, page])
  if (reduceMotion) return undefined
  return {
    opacity: progress.interpolate({ inputRange: [0, 1], outputRange: [0.65, 1] }),
    transform: [{ translateY: progress.interpolate({ inputRange: [0, 1], outputRange: [offset, 0] }) }],
  }
}
