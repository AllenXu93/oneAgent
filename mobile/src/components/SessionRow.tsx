import { Pressable, StyleSheet, Text, View } from 'react-native'

import type { Session } from '@/lib/api'
import { isLive, relative, statusLabel, statusTone, title } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { StatusDot, toneColor } from './StatusDot'

export function SessionRow({ session, onPress }: { session: Session; onPress: () => void }) {
  const { c } = useTheme()
  const tone = statusTone(session)
  const live = isLive(session)
  const meta = [session.engine, session.machine, session.model, relative(session.updated_at)]
    .filter(Boolean)
    .join(' · ')

  return (
    <Pressable
      onPress={onPress}
      style={({ pressed }) => [styles.row, { backgroundColor: pressed ? c.hover : 'transparent' }]}
    >
      <View style={styles.dot}>
        <StatusDot tone={tone} c={c} />
      </View>
      <View style={styles.text}>
        <View style={styles.head}>
          <Text style={[styles.title, { color: c.text }]} numberOfLines={1}>
            {title(session)}
          </Text>
          {live ? (
            <Text style={[styles.state, { color: toneColor(c, tone) }]}>{statusLabel(session)}</Text>
          ) : null}
        </View>
        <Text style={[styles.meta, { color: c.muted }]} numberOfLines={1}>
          {meta}
        </Text>
      </View>
    </Pressable>
  )
}

const styles = StyleSheet.create({
  row: {
    flexDirection: 'row',
    gap: 10,
    paddingHorizontal: 16,
    paddingVertical: 10,
    minHeight: 56,
  },
  dot: {
    paddingTop: 7,
    width: 10,
    alignItems: 'center',
  },
  text: {
    flex: 1,
    gap: 3,
  },
  head: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  title: {
    flex: 1,
    fontSize: 15,
    lineHeight: 20,
    fontWeight: '500',
  },
  state: {
    fontSize: 11,
  },
  meta: {
    fontSize: 12,
    lineHeight: 16,
  },
})
