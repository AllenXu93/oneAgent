import { Platform } from 'react-native'
import * as Haptics from 'expo-haptics'

// Haptics are a courtesy, never a failure: a device without a haptic engine
// (or the web build) silently skips them.
const supported = Platform.OS === 'ios' || Platform.OS === 'android'

export function hapticSuccess() {
  if (!supported) return
  void Haptics.notificationAsync(Haptics.NotificationFeedbackType.Success).catch(() => {})
}

export function hapticError() {
  if (!supported) return
  void Haptics.notificationAsync(Haptics.NotificationFeedbackType.Error).catch(() => {})
}

export function hapticLight() {
  if (!supported) return
  void Haptics.impactAsync(Haptics.ImpactFeedbackStyle.Light).catch(() => {})
}
