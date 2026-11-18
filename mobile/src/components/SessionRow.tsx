import { memo } from 'react'
import { Pressable, StyleSheet, Text, View } from 'react-native'
import { Star } from 'lucide-react-native'

import type { Session } from '@/lib/api'
import { isLive, relative, statusLabel, statusTone, title } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { StatusDot, toneColor } from './StatusDot'

// The callbacks take the row instead of closing over it, so the list can pass
// one stable pair and leave unchanged rows alone when a push or the clock
// re-renders the screen.
export const SessionRow = memo(function SessionRow({
  session,
  followed,
  unread,
  depth = 0,
  onFollow,
  onPress,
}: {
  session: Session
  followed?: boolean
  /** The session changed since the user last opened it. */
  unread?: boolean
  /** Nesting under a workspace or directory row. */
  depth?: number
  onFollow?: (session: Session) => void
  onPress: (session: Session) => void
}) {
  const { c } = useTheme()
  const tone = statusTone(session)
  const live = isLive(session)
  const meta = [session.engine, session.machine, session.model, relative(session.updated_at)]
    .filter(Boolean)
    .join(' · ')

  return (
    <Pressable
      onPress={() => onPress(session)}
      style={({ pressed }) => [
        styles.row,
        { paddingLeft: 16 + depth * 14, backgroundColor: pressed ? c.hover : 'transparent' },
      ]}
    >
      <View style={styles.dot}>
        <StatusDot tone={tone} c={c} />
      </View>
      <View style={styles.text}>
        <View style={styles.head}>
          <Text
            style={[styles.title, { color: c.text, fontWeight: unread ? '600' : '500' }]}
            numberOfLines={1}
          >
            {title(session)}
          </Text>
          {unread ? (
            <View
              style={[styles.unread, { backgroundColor: c.accent }]}
              accessibilityLabel="未读"
            />
          ) : null}
          {live ? (
            <Text style={[styles.state, { color: toneColor(c, tone) }]}>{statusLabel(session)}</Text>
          ) : null}
        </View>
        <Text style={[styles.meta, { color: c.muted }]} numberOfLines={1}>
          {meta}
        </Text>
      </View>
      {onFollow ? (
        <Pressable
          onPress={() => onFollow(session)}
          hitSlop={10}
          accessibilityRole="button"
          accessibilityLabel={followed ? '取消关注' : '关注'}
          style={styles.follow}
        >
          <Star
            size={15}
            color={followed ? c.accent : c.muted}
            fill={followed ? c.accent : 'transparent'}
            strokeWidth={1.7}
          />
        </Pressable>
      ) : null}
    </Pressable>
  )
})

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
  unread: {
    width: 6,
    height: 6,
    borderRadius: 3,
  },
  meta: {
    fontSize: 12,
    lineHeight: 16,
  },
  follow: {
    alignSelf: 'center',
    padding: 4,
  },
})
