import { View } from 'react-native'

import type { Tone } from '@/lib/format'
import type { Palette } from '@/lib/theme'

export function toneColor(c: Palette, tone: Tone): string {
  switch (tone) {
    case 'run':
      return c.running
    case 'wait':
      return c.warning
    case 'fail':
      return c.danger
    case 'ok':
      return c.success
    default:
      return c.muted
  }
}

export function StatusDot({ tone, size = 8, c }: { tone: Tone; size?: number; c: Palette }) {
  return (
    <View
      style={{
        width: size,
        height: size,
        borderRadius: size / 2,
        backgroundColor: toneColor(c, tone),
      }}
    />
  )
}
