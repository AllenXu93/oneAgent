import { useEffect, useState } from 'react'
import { Animated, Dimensions, Easing, Keyboard, Platform, type KeyboardEvent } from 'react-native'
import { useSafeAreaInsets } from 'react-native-safe-area-context'

// Animate only the space below the composer. A screen-wide LayoutAnimation
// also animates changes inside multiline inputs, cards and the transcript.
export function KeyboardInset() {
  const { bottom } = useSafeAreaInsets()
  const [height] = useState(() => new Animated.Value(bottom))
  useEffect(() => {
    if (Platform.OS === 'web') {
      height.setValue(bottom)
      return
    }
    const ios = Platform.OS === 'ios'
    function inset(screenY?: number) {
      if (screenY == null) return bottom
      // Android already resizes the window.
      return ios ? Math.max(bottom, Dimensions.get('window').height - screenY) : 0
    }
    height.setValue(inset(Keyboard.metrics()?.screenY))
    function move(event: KeyboardEvent, hide = false) {
      const toValue = inset(hide ? undefined : event.endCoordinates.screenY)
      height.stopAnimation()
      if (!ios || !event.duration) {
        height.setValue(toValue)
        return
      }
      Animated.timing(height, {
        toValue, duration: event.duration, useNativeDriver: false,
        easing: event.easing === 'linear' ? Easing.linear : Easing.bezier(0.25, 0.1, 0.25, 1),
        isInteraction: false,
      }).start()
    }
    const change = Keyboard.addListener(ios ? 'keyboardWillChangeFrame' : 'keyboardDidShow', event => move(event))
    const hide = Keyboard.addListener(ios ? 'keyboardWillHide' : 'keyboardDidHide', event => move(event, true))
    return () => {
      change.remove()
      hide.remove()
      height.stopAnimation()
    }
  }, [height, bottom])
  return <Animated.View pointerEvents="none" style={{ height, flexShrink: 0 }} />
}
