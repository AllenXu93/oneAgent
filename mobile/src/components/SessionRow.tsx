import { memo, useState } from 'react'
import { Pressable, StyleSheet, Text, View } from 'react-native'
import { ChevronRight, Folder, FolderOpen, Layers, Pin, Star } from 'lucide-react-native'

import type { ListRow } from '@/lib/tree'
import type { Session } from '@/lib/api'
import { relative, statusLabel, statusTone, title } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { StatusDot, toneColor } from './StatusDot'

const statusNames = new Map([
  ['waiting', '待回答'],
  ['等回答', '待回答'],
  ['blocked', '受阻'],
  ['interrupted', '已中断'],
])

// The callbacks take the row instead of closing over it, so the list can pass
// one stable pair and leave unchanged rows alone when a push or the clock
// re-renders the screen.
export const SessionRow = memo(function SessionRow({
  session,
  rowKey,
  onReveal,
  followed,
  unread,
  label,
  childCount = 0,
  expanded = false,
  forcedOpen = false,
  depth = 0,
  workspaceTree = false,
  onFollow,
  onToggle,
  onPress,
}: {
  session: Session
  rowKey: string
  onReveal: (key: string) => void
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
  workspaceTree?: boolean
  onFollow?: (session: Session) => void
  onToggle?: (session: Session) => void
  onPress: (session: Session) => void
}) {
  const { c } = useTheme()
  const tone = statusTone(session)
  const attention = tone === 'run' || tone === 'wait' || tone === 'fail'
  const status = statusLabel(session)
  const state = statusNames.get(status) ?? status
  const name = label || title(session)
  const isAgent = !!session.parent_thread_id && session.parent_thread_id !== session.native_id
  // The whole row answers a touch, not just the middle column: pressing the
  // disclosure or the star lights the row too, so the feedback spans its width.
  const [pressed, setPressed] = useState(false)
  const press = { onPressIn: () => setPressed(true), onPressOut: () => setPressed(false) }
  const meta = [session.engine, session.machine, isAgent ? '子 Agent' : '', session.model]
    .filter(Boolean)
    .join(' · ')
  // The time is its own element so a long engine/model never ellipsizes it
  // away; the row always ends with "5 分钟前" when the clock is known.
  const updated = relative(session.updated_at)
  const rowLabel = [
    `打开${isAgent ? '子 Agent' : '会话'} ${name}`,
    state, session.pin?.value ? '已置顶' : '', unread ? '未读' : '', session.machine, session.engine, session.model, updated,
  ].filter(Boolean).join('，')

  return (
    <View
      style={[
        styles.row,
        {
          paddingLeft: 16 + Math.min(depth, 4) * 12 + (workspaceTree && depth > 0 ? 28 : 0),
          backgroundColor: pressed ? c.hover : 'transparent',
          borderColor: c.border,
        },
      ]}
    >
      <Pressable
        {...press}
        onPress={() => onPress(session)}
        accessibilityRole="button"
        onLongPress={() => onReveal(rowKey)}
        accessibilityHint="长按显示关注、置顶和归档操作"
        accessibilityActions={[{ name: 'reveal', label: '显示会话操作' }]}
        onAccessibilityAction={({ nativeEvent }) => {
          if (nativeEvent.actionName === 'reveal') onReveal(rowKey)
        }}
        accessibilityLabel={rowLabel}
        style={styles.main}
      >
        <View style={styles.text}>
          <View style={styles.head}>
            <Text
              style={[styles.title, { color: c.text, fontWeight: unread ? '700' : '600' }]}
              numberOfLines={2}
            >
              {name}
            </Text>
            {unread ? (
              <View style={[styles.unread, { backgroundColor: c.accent }]} />
            ) : null}
            {attention ? (
              <View style={styles.state}>
                <StatusDot size={6} tone={tone} c={c} />
                <Text style={[styles.stateLabel, { color: toneColor(c, tone) }]}>{state}</Text>
              </View>
            ) : null}
          </View>
          <View style={styles.metaRow}>
            {session.pin?.value ? <Pin size={13} color={c.text} /> : null}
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
      {childCount > 0 && onToggle ? (
        <Pressable
          {...press}
          onPress={() => onToggle(session)}
          disabled={forcedOpen}
          accessibilityRole="button"
          accessibilityState={{ expanded, disabled: forcedOpen }}
          accessibilityLabel={`${expanded ? '收起' : '展开'} ${name} 的子 Agent，${childCount} 个`}
          accessibilityHint={forcedOpen ? '已展开以显示匹配或置顶的会话' : undefined}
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
      ) : null}
      {onFollow ? (
        <Pressable
          {...press}
          onPress={() => onFollow(session)}
          accessibilityRole="button"
          accessibilityLabel={`${followed ? '取消关注' : '关注'} ${name}`}
          accessibilityState={{ selected: followed }}
          style={styles.follow}
        >
          <Star
            size={17}
            color={followed ? c.accent : c.muted}
            fill={followed ? c.accent : 'transparent'}
            strokeWidth={1.7}
          />
        </Pressable>
      ) : null}
    </View>
  )
})

export function BranchRow({
  row,
  open,
  onPress,
}: {
  row: ListRow
  open: boolean
  onPress: () => void
}) {
  const { c } = useTheme()
  return (
    <Pressable
      onPress={onPress}
      disabled={row.forcedOpen}
      accessibilityRole="button"
      accessibilityState={{ expanded: open, disabled: row.forcedOpen }}
      accessibilityLabel={`${row.project ? '项目' : row.workspace ? '工作空间' : '目录'} ${row.name}`}
      accessibilityHint={row.forcedOpen ? '已展开以显示匹配或置顶的会话' : row.path}
      style={({ pressed }) => [
        styles.branch,
        {
          paddingLeft: 16 + Math.min(row.depth, 4) * 12,
          backgroundColor: pressed ? c.hover : 'transparent',
        },
      ]}
    >
      <ChevronRight
        size={14}
        color={c.muted}
        strokeWidth={1.8}
        style={{ transform: [{ rotate: open ? '90deg' : '0deg' }] }}
      />
      {row.workspace || row.project ? (
        <Layers size={14} color={c.muted} strokeWidth={1.7} />
      ) : open ? (
        <FolderOpen size={14} color={c.muted} strokeWidth={1.7} />
      ) : (
        <Folder size={14} color={c.muted} strokeWidth={1.7} />
      )}
      <Text style={[styles.branchName, { color: c.text }]} numberOfLines={1}>
        {row.name}
      </Text>
      <Text style={[styles.branchCount, { color: c.muted }]}>{row.count ?? 0}</Text>
    </Pressable>
  )
}

const styles = StyleSheet.create({
  branch: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    minHeight: 44,
    paddingRight: 16,
    paddingVertical: 7,
  },
  branchName: {
    flex: 1,
    minWidth: 0,
    fontSize: 13,
    fontWeight: '500',
  },
  branchCount: {
    fontSize: 11,
  },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    paddingRight: 8,
    minHeight: 60,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  disclosure: {
    width: 44,
    minHeight: 44,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    gap: 2,
  },
  childCount: {
    fontSize: 11.5,
  },
  main: {
    flex: 1,
    minWidth: 0,
    minHeight: 60,
    justifyContent: 'center',
    paddingVertical: 10,
  },
  text: {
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
    fontSize: 16,
    lineHeight: 22,
  },
  state: {
    flexDirection: 'row',
    alignItems: 'center',
    flexShrink: 1,
    gap: 4,
  },
  stateLabel: {
    fontSize: 12,
    fontWeight: '600',
    flexShrink: 1,
  },
  unread: {
    width: 7,
    height: 7,
    borderRadius: 4,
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
