import { usePathname } from 'expo-router'
import * as SplashScreen from 'expo-splash-screen'
import { useEffect, useState } from 'react'
import { Animated, Easing, StyleSheet, Text, View } from 'react-native'

import { LaunchMark } from './LaunchMark'
import { useAuth } from '@/lib/auth'
import { useGatewayFeed } from '@/lib/gatewayStream'
import { useTheme } from '@/lib/theme'

// Mounted once above the navigator. A cached list, a network error or an
// explicit destination can all release the screen without a gateway round trip.
export function LaunchScreen({ onFinish }: { onFinish: (done: true) => void }) {
  const { c, reduceMotion } = useTheme()
  const { ready, signedIn } = useAuth()
  const { list, error } = useGatewayFeed()
  const path = usePathname()
  const [expired, setExpired] = useState(false)
  const [opacity] = useState(() => new Animated.Value(1))
  const [phase] = useState(() => new Animated.Value(0))
  const waiting = ready && signedIn && path === '/' && !list && !error && !expired
  const finished = ready && !waiting

  useEffect(() => {
    if (!waiting) return
    const timer = setTimeout(() => setExpired(true), 1200)
    return () => clearTimeout(timer)
  }, [waiting])

  useEffect(() => {
    if (reduceMotion) return
    const cycle = Animated.loop(Animated.timing(phase, {
      toValue: 1, duration: 1900, easing: Easing.linear, useNativeDriver: true, isInteraction: false,
    }))
    cycle.start()
    return () => cycle.stop()
  }, [phase, reduceMotion])

  useEffect(() => {
    if (!finished) return
    const fade = Animated.timing(opacity, { toValue: 0, duration: 200, useNativeDriver: true })
    fade.start(result => { if (result.finished) onFinish(true) })
    return () => fade.stop()
  }, [finished, opacity, onFinish])

  const translateX = reduceMotion ? 54 : phase.interpolate({
    inputRange: [0, 0.5, 1], outputRange: [0, 108, 0],
  })

  return (
    <Animated.View
      style={[StyleSheet.absoluteFill, styles.launch, { backgroundColor: c.canvas, opacity }]}
      pointerEvents={finished ? 'none' : 'auto'}
      onLayout={SplashScreen.hide}
    >
      <LaunchMark phase={reduceMotion ? undefined : phase} />
      <View style={styles.caption}>
        <Text style={[styles.name, { color: c.text }]}>oneAgent</Text>
        <View style={styles.track}>
          <Animated.View style={[styles.segment, { transform: [{ translateX }] }]} />
        </View>
        <Text accessibilityLiveRegion="polite" style={[styles.status, { color: c.muted }]}>
          {ready && signedIn ? '正在加载会话…' : '正在读取连接设置…'}
        </Text>
      </View>
    </Animated.View>
  )
}

const styles = StyleSheet.create({
  launch: { alignItems: 'center', justifyContent: 'center' },
  // Keep the logo aligned with the native splash through the first React frame.
  caption: { position: 'absolute', top: '50%', marginTop: 72, alignItems: 'center' },
  name: { fontSize: 30, fontWeight: '700', letterSpacing: -1 },
  track: { width: 156, height: 3, borderRadius: 2, marginTop: 24, backgroundColor: 'rgba(23,152,220,0.14)' },
  segment: { width: 48, height: 3, borderRadius: 2, backgroundColor: '#1798DC' },
  status: { marginTop: 14, fontSize: 13, textAlign: 'center' },
})
