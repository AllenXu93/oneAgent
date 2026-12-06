import { memo, useState } from 'react'
import { Pressable, StyleSheet, Text, View } from 'react-native'
import { ChevronRight, Star } from 'lucide-react-native'

import type { Session } from '@/lib/api'
import { relative, statusLabel, statusTone, title } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { StatusDot, toneColor } from './StatusDot'

// The callbacks take the row instead of closing over it, so the list can pass
// one stable pair and leave unchanged rows alone when a push or the clock
// re-renders the screen.
export const SessionRow = memo(function SessionRow({
  session,
  followed,
  unread,
  label,
  childCount = 0,
  expanded = false,
  forcedOpen = false,
  depth = 0,
  onFollow,
  onToggle,
  onPress,
}: {
  session: Session
  followed?: boolean
  /** The session changed since the user last opened it. */
  unread?: boolean
  /** Display label; the native title remains on the original session. */
  label?: string
  childCount?: number
  expanded?: boolean
  forcedOpen?: boolean
  /** Nesting under a workspace or directory row. */
  depth?: number
  onFollow?: (session: Session) => void
  onToggle?: (session: Session) => void
  onPress: (session: Session) => void
}) {
  const { c } = useTheme()
  const tone = statusTone(session)
  // A settled session carries no mark; the title and time are the whole row.
  const attention = tone === 'run' || tone === 'wait' || tone === 'fail'
  const name = label || title(session)
  const isAgent = !!session.parent_thread_id && session.parent_thread_id !== session.native_id
  // The whole row answers a touch, not just the middle column: pressing the
  // disclosure or the star lights the row too, so the feedback spans its width.
  const [pressed, setPressed] = useState(false)
  const press = { onPressIn: () => setPressed(true), onPressOut: () => setPressed(false) }
  const meta = [isAgent ? '子 Agent' : '', session.engine, session.machine, session.model]
    .filter(Boolean)
    .join(' · ')
  // The time is its own element so a long engine/model never ellipsizes it
  // away; the row always ends with "5 分钟前" when the clock is known.
  const updated = relative(session.updated_at)

  return (
    <View
      style={[
        styles.row,
        {
          paddingLeft: 8 + Math.min(depth, 4) * 12,
          backgroundColor: pressed ? c.hover : 'transparent',
        },
      ]}
    >
      {childCount > 0 && onToggle ? (
        <Pressable
          {...press}
          onPress={() => onToggle(session)}
          disabled={forcedOpen}
          accessibilityRole="button"
          accessibilityState={{ expanded, disabled: forcedOpen }}
          accessibilityLabel={`${expanded ? '收起' : '展开'} ${name} 的子 Agent，${childCount} 个`}
          accessibilityHint={forcedOpen ? '筛选结果的祖先已展开' : undefined}
          style={styles.disclosure}
        >
          <ChevronRight
            size={14}
            color={c.muted}
            strokeWidth={1.8}
            style={{ transform: [{ rotate: expanded ? '90deg' : '0deg' }] }}
          />
          <Text style={[styles.childCount, { color: c.muted }]}>{childCount}</Text>
        </Pressable>
      ) : <View style={styles.spacer} />}
      <Pressable
        {...press}
        onPress={() => onPress(session)}
        accessibilityRole="button"
        accessibilityLabel={`打开${isAgent ? '子 Agent' : '会话'} ${name}`}
        style={styles.main}
      >
        <View style={styles.dot}>
          {attention ? <StatusDot tone={tone} c={c} /> : null}
        </View>
        <View style={styles.text}>
          <View style={styles.head}>
            <Text
              style={[styles.title, { color: c.text, fontWeight: unread ? '600' : '500' }]}
              numberOfLines={1}
            >
              {name}
            </Text>
            {unread ? (
              <View
                // A finished answer stays green; the accent is nearly black
                // in this palette and would read as a hole, not a state.
                style={[styles.unread, { backgroundColor: tone === 'ok' ? c.success : c.accent }]}
                accessibilityLabel="未读"
              />
            ) : null}
            {attention ? (
              <Text style={[styles.state, { color: toneColor(c, tone) }]} numberOfLines={1}>
                {statusLabel(session)}
              </Text>
            ) : null}
          </View>
          <View style={styles.metaRow}>
            <Text style={[styles.meta, { color: c.muted }]} numberOfLines={1}>
              {meta}
            </Text>
            {updated ? (
              <Text style={[styles.time, { color: c.muted }]} numberOfLines={1}>
                {updated}
              </Text>
            ) : null}
          </View>
        </View>
      </Pressable>
      {onFollow ? (
        <Pressable
          {...press}
          onPress={() => onFollow(session)}
          accessibilityRole="button"
          accessibilityLabel={`${followed ? '取消收藏' : '收藏'} ${name}`}
          accessibilityState={{ selected: followed }}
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
    </View>
  )
})

const styles = StyleSheet.create({
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    paddingRight: 8,
    minHeight: 56,
  },
  disclosure: {
    width: 44,
    minHeight: 44,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 2,
  },
  // A row without child agents still leaves the disclosure's width. Eighteen
  // points is exactly what puts its title under the parent directory's name:
  // directory name = 16 + 12·depth + 14 + 6 + 14 + 6, and a session one level
  // deeper starts at 8 + 12·(depth+1) + 18, both 56 + 12·depth.
  spacer: {
    width: 18,
    minHeight: 44,
  },
  childCount: {
    fontSize: 11.5,
  },
  main: {
    flex: 1,
    minWidth: 0,
    minHeight: 56,
    flexDirection: 'row',
    gap: 8,
    paddingVertical: 10,
  },
  dot: {
    paddingTop: 7,
    width: 10,
    alignItems: 'center',
  },
  text: {
    flex: 1,
    minWidth: 0,
    gap: 3,
  },
  head: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
  },
  title: {
    flex: 1,
    minWidth: 0,
    fontSize: 15,
    lineHeight: 20,
    fontWeight: '500',
  },
  state: {
    fontSize: 11,
    maxWidth: 66,
  },
  unread: {
    width: 6,
    height: 6,
    borderRadius: 3,
  },
  metaRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  meta: {
    flex: 1,
    minWidth: 0,
    fontSize: 12,
    lineHeight: 16,
  },
  time: {
    fontSize: 12,
    lineHeight: 16,
  },
  follow: {
    width: 44,
    minHeight: 44,
    alignItems: 'center',
    justifyContent: 'center',
  },
})
