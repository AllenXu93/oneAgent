import { Fragment, memo } from 'react'
import { Animated, Image, StyleSheet, Text, useWindowDimensions, View } from 'react-native'
import Svg, { Path } from 'react-native-svg'

import { useTheme } from '@/lib/theme'

// These are supported agents, not an inventory of the connected machine.
// Match the session list assets, including Grok (assets/engines/LobeHub-LICENSE.txt).
const agents = [
  { name: 'Claude', icon: require('../../assets/engines/claude.png'), x: -140, y: 60, color: '#E17B56', size: 1.24 },
  { name: 'Codex', icon: require('../../assets/engines/codex.png'), x: -78, y: 111, color: '#38AD94', size: 1.24 },
  { name: 'Antigravity', icon: require('../../assets/engines/agy.png'), x: 0, y: 146, color: '#4599ED', size: 1.24 },
  { name: 'Pi', icon: require('../../assets/engines/pi.png'), x: 78, y: 111, color: '#9582EC', size: 1 },
  { name: 'Grok', icon: require('../../assets/engines/grok.png'), x: 140, y: 60, color: '#7C94B6', size: 0.62 },
]

// Sample the quadratic paths once per layout. Animated interpolates on the
// native thread, so moving the dots doesn't rerender the navigator or SVG.
const steps = Array.from({ length: 17 }, (_, i) => i / 16)

export const LaunchMark = memo(function LaunchMark({ phase, compact = false }: {
  phase?: Animated.Value
  compact?: boolean
}) {
  const { c } = useTheme()
  const { width, height } = useWindowDimensions()
  const scale = compact ? Math.min(0.78, (width - 48) / 350) : Math.min(1, width / 350, height / 460)
  const cx = 175 * scale
  const cy = (compact ? 126 : 192) * scale
  const radius = 21 * scale
  const hub = compact ? 42 : 66
  const nodes = agents.map(agent => ({
    ...agent, x: agent.x * scale, y: agent.y * scale * (compact ? 0.7 : 1),
  }))

  return (
    <View
      aria-hidden
      style={[
        { width: cx * 2, height: cy + hub, alignSelf: 'center' },
        !compact && { position: 'absolute', top: '50%', marginTop: -cy },
      ]}
    >
      <Svg width={cx * 2} height={cy + hub}>
        {nodes.map(({ name, x, y, color }) => (
          <Path key={name} d={`M${cx + x} ${cy - y} Q${cx + x} ${cy} ${cx} ${cy}`}
            fill="none" stroke={color} strokeOpacity={0.4} strokeWidth={1.4} />
        ))}
      </Svg>
      {nodes.map(({ name, x, y, color, icon, size }, i) => {
        const u = phase && Animated.modulo(Animated.add(phase, i / nodes.length), 1)
        const project = (at: (t: number) => number) =>
          u ? u.interpolate({ inputRange: steps, outputRange: steps.map(at) }) : at(0.38)
        const side = radius * 2 * size
        return (
          <Fragment key={name}>
            <Animated.View style={[styles.dot, { left: cx - 2.5, top: cy - 2.5, backgroundColor: color, transform: [
              { translateX: project(t => x * (1 - t * t)) },
              { translateY: project(t => -y * (1 - t) ** 2) },
            ] }]} />
            {!compact && <Text allowFontScaling={false} style={[styles.label, {
              color: c.muted, left: cx + x - 42, top: cy - y - radius - 20,
            }]}>{name}</Text>}
            <View style={[styles.tile, {
              left: cx + x - radius, top: cy - y - radius, width: 2 * radius, height: 2 * radius,
              borderRadius: radius / 2, backgroundColor: name === 'Grok' ? '#20242A' : c.surface,
              boxShadow: `0 3px 10px ${color}33`,
            }]}>
              <Image source={icon} style={{ width: side, height: side }} />
            </View>
          </Fragment>
        )
      })}
      <View style={[styles.halo, { width: hub * 2, height: hub * 2, left: cx - hub, top: cy - hub }]}>
        <View style={styles.inner}>
          <Image source={require('../../assets/splash-icon.png')} style={{ width: compact ? 64 : 96, height: compact ? 64 : 96 }} />
        </View>
      </View>
    </View>
  )
})

const styles = StyleSheet.create({
  tile: { position: 'absolute', alignItems: 'center', justifyContent: 'center', overflow: 'hidden' },
  label: { position: 'absolute', width: 84, fontSize: 11, fontWeight: '500', textAlign: 'center' },
  dot: { position: 'absolute', width: 5, height: 5, borderRadius: 3 },
  halo: {
    position: 'absolute', borderRadius: 66, backgroundColor: 'rgba(23,152,220,0.06)',
    alignItems: 'center', justifyContent: 'center',
  },
  inner: {
    width: '82%', height: '82%', borderRadius: 58, backgroundColor: 'rgba(23,152,220,0.1)',
    alignItems: 'center', justifyContent: 'center',
  },
})
