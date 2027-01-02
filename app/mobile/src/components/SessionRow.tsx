import { memo, useState } from 'react'
import { ActivityIndicator, Image, Pressable, StyleSheet, Text, View, type ImageSourcePropType } from 'react-native'
import { ChevronDown, ChevronRight, CircleHelp, CornerDownRight, Folder, FolderOpen, GitBranch, Layers, Pin } from 'lucide-react-native'

import type { ListRow } from '@/lib/tree'
import type { Session } from '@/lib/api'
import { relative, sessionLocation, statusLabel, statusTone, title } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { StatusDot } from './StatusDot'

// Same icons as app/desktop/resources/engines, plus Grok from
// @lobehub/icons-static-png@2.13.0/dark/grok.png (see assets/engines/LobeHub-LICENSE.txt).
const engineIcons = new Map<string, ImageSourcePropType>([
  ['agy', require('../../assets/engines/agy.png')],
  ['claude', require('../../assets/engines/claude.png')],
  ['codex', require('../../assets/engines/codex.png')],
  ['grok', require('../../assets/engines/grok.png')],
  ['pi', require('../../assets/engines/pi.png')],
])

// The callbacks take the row instead of closing over it, so the list can pass
// one stable pair and leave unchanged rows alone when a push or the clock
// re-renders the screen.
export const SessionRow = memo(function SessionRow({
  session,
  rowKey,
  updated = relative(session.updated_at),
  onReveal,
  unread,
  label,
  workspaceName,
  hiddenRunning,
  hiddenWaiting,
  preview,
  agentDepth = 0,
  childCount = 0,
  expanded = false,
  forcedOpen = false,
  depth = 0,
  workspaceTree = false,
  onToggle,
  onPress,
}: {
  session: Session
  rowKey: string
  updated?: string
  onReveal: (key: string) => void
  /** The session changed since the user last opened it. */
  unread?: boolean
  /** Display label; the native title remains on the original session. */
  label?: string
  workspaceName?: string
  hiddenRunning?: boolean
  hiddenWaiting?: boolean
  preview?: boolean
  agentDepth?: number
  childCount?: number
  expanded?: boolean
  forcedOpen?: boolean
  /** Nesting under a workspace or directory row. */
  depth?: number
  workspaceTree?: boolean
  onToggle?: (session: Session, isOpen: boolean) => void
  onPress: (session: Session) => void
}) {
  const { c, display } = useTheme()
  const compact = display?.density === 'compact'
  const tone = statusTone(session)
  const status = statusLabel(session)
  const state = status === '等回答' ? '待回答' : status
  const name = label || title(session)
  const isAgent = !!session.parent_thread_id && session.parent_thread_id !== session.native_id
  // The whole row answers a touch, not just the middle column: pressing the
  // disclosure or the time lights the row too, so the feedback spans its width.
  const [pressed, setPressed] = useState(false)
  const press = { onPressIn: () => setPressed(true), onPressOut: () => setPressed(false) }
  const engine = session.engine?.trim().toLowerCase()
  const icon = engineIcons.get(engine)
  const directoryDepth = depth - agentDepth
  const inset = workspaceTree && directoryDepth > 0 ? 24 + Math.min(directoryDepth - 1, 3) * 10 : 17
  const hasChildren = childCount > 0 && !!onToggle
  const Disclosure = expanded ? ChevronDown : ChevronRight
  const location = sessionLocation(session, workspaceName)
  const meta = [location, session.machine]
    .filter(Boolean)
    .join(' · ')
  const rowLabel = [
    `${preview ? '预览' : '打开'}${isAgent ? '子 Agent' : '会话'} ${name}`,
    state, session.is_worktree ? '独立工作树' : '', session.pin?.value ? '已置顶' : '', unread ? '未读' : '', session.machine, session.engine, location, updated,
  ].filter(Boolean).join('，')

  return (
    <View
      style={[
        styles.row,
        !compact && styles.comfortable,
        {
          paddingLeft: inset + Math.min(Math.max(agentDepth - 1, 0), 2) * 20,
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
        accessibilityHint="长按显示置顶和归档操作"
        accessibilityActions={[{ name: 'reveal', label: '显示会话操作' }]}
        onAccessibilityAction={({ nativeEvent }) => {
          if (nativeEvent.actionName === 'reveal') onReveal(rowKey)
        }}
        accessibilityLabel={rowLabel}
        style={[styles.main, !compact && styles.comfortable]}
      >
        {agentDepth > 0 ? (
          <View style={styles.connector}>
            <CornerDownRight size={14} strokeWidth={1.6} color={c.muted} />
          </View>
        ) : null}
        <View style={styles.avatar}>
          {icon ? (
            <Image
              source={icon}
              style={[styles.engineIcon, engine === 'pi' && styles.tile, engine === 'grok' && styles.grok]}
              accessible={false}
              fadeDuration={0}
            />
          ) : (
            <Text style={[styles.initial, { color: c.text, backgroundColor: c.hover }]}>
              {engine?.[0]?.toUpperCase() || '?'}
            </Text>
          )}
        </View>
        <View style={styles.text}>
          <View style={styles.head}>
            <Text
              style={[styles.title, !compact && styles.largeTitle, { color: c.text, fontWeight: unread ? '700' : '500' }]}
              numberOfLines={1}
              ellipsizeMode="tail"
            >
              {name}
            </Text>
            {unread ? (
              <View style={[styles.unread, { backgroundColor: c.accent }]} />
            ) : null}
          </View>
          <View style={styles.metaRow}>
            {session.pin?.value ? <Pin size={12} color={c.accent} strokeWidth={2} /> : null}
            {session.is_worktree ? <GitBranch size={13} color={c.muted} /> : null}
            {hiddenWaiting ? <Text numberOfLines={1} style={[styles.childAlert, { color: c.warning }]}>子任务待回答</Text> : null}
            <Text style={[styles.meta, { color: c.muted }]} numberOfLines={1}>
              {meta}
            </Text>
          </View>
        </View>
      </Pressable>
      {hasChildren ? (
        <Pressable
          {...press}
          onPress={() => onToggle(session, expanded)}
          disabled={forcedOpen}
          accessibilityRole="button"
          accessibilityState={{ expanded, disabled: forcedOpen }}
          accessibilityLabel={`${expanded ? '收起' : '展开'} ${name} 的子 Agent，${childCount} 个${hiddenWaiting ? '，有子 Agent 待处理' : ''}${hiddenRunning ? '，有子 Agent 运行中' : ''}`}
          accessibilityHint={forcedOpen ? '已展开以显示匹配或置顶的会话' : undefined}
          style={styles.disclosure}
        >
          <View style={styles.childSummary}>
            {hiddenRunning && tone !== 'run' ? <ActivityIndicator size="small" color={c.running} style={styles.running} /> : null}
            <Text style={[styles.childCount, { color: hiddenRunning ? c.running : c.muted }]} numberOfLines={1}>{childCount}</Text>
            <Disclosure size={13} color={c.muted} strokeWidth={1.8} />
          </View>
        </Pressable>
      ) : null}
      <Pressable
        {...press}
        accessible={false}
        onPress={() => onPress(session)}
        onLongPress={() => onReveal(rowKey)}
        style={[styles.trailing, !compact && styles.comfortable]}
      >
        <View style={[styles.status, !compact && styles.largeStatus]}>
          {tone === 'run'
            ? <ActivityIndicator size="small" color={c.running} style={styles.running} />
            : tone === 'wait' && session.status === 'in_progress'
              ? <Text numberOfLines={1} style={{ fontSize: 11, fontWeight: '600', color: c.warning }}>{state}</Text>
              : tone === 'wait' || tone === 'fail' ? <StatusDot size={9} tone={tone} c={c} /> : null}
        </View>
        <Text style={[styles.time, { color: c.muted }]} numberOfLines={1}>{updated}</Text>
      </Pressable>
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
  const Disclosure = open ? ChevronDown : ChevronRight
  return (
    <Pressable
      onPress={onPress}
      disabled={row.forcedOpen}
      accessibilityRole="button"
      accessibilityState={{ expanded: open, disabled: row.forcedOpen }}
      accessibilityLabel={`${row.project ? '项目' : row.workspace ? '工作空间' : '目录'} ${row.name}${row.hiddenWaiting ? '，有会话待处理' : ''}${row.hiddenRunning ? '，有会话运行中' : ''}`}
      accessibilityHint={row.forcedOpen ? '已展开以显示匹配或置顶的会话' : row.path}
      style={({ pressed }) => [
        styles.branch,
        {
          paddingLeft: 16 + Math.min(row.depth, 4) * 12,
          backgroundColor: pressed ? c.hover : 'transparent',
        },
      ]}
    >
      <Disclosure size={14} color={c.muted} strokeWidth={1.8} />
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
      {row.hiddenWaiting ? <CircleHelp size={16} color={c.warning} /> : null}
      {row.hiddenRunning ? <ActivityIndicator size="small" color={c.running} style={styles.running} /> : null}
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
    fontSize: 15,
    fontWeight: '500',
  },
  branchCount: {
    fontSize: 11,
  },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    paddingRight: 15,
    minHeight: 52,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  comfortable: { minHeight: 68 },
  largeTitle: { fontSize: 16, lineHeight: 22 },
  trailing: {
    minWidth: 72,
    minHeight: 52,
    flexShrink: 0,
    alignItems: 'flex-end',
    justifyContent: 'center',
    paddingLeft: 6,
    gap: 4,
  },
  status: { height: 19, justifyContent: 'center' },
  largeStatus: { height: 22 },
  childAlert: { fontSize: 12, fontWeight: '600', flexShrink: 1 },
  disclosure: {
    flexShrink: 0,
    minWidth: 44,
    minHeight: 44,
    paddingLeft: 6,
    alignItems: 'flex-end',
    justifyContent: 'center',
    gap: 2,
  },
  childSummary: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
  },
  childCount: {
    fontSize: 11,
    lineHeight: 19,
    fontVariant: ['tabular-nums'],
  },
  main: {
    flex: 1,
    minWidth: 0,
    minHeight: 52,
    flexDirection: 'row',
    alignItems: 'center',
    paddingVertical: 7,
  },
  connector: { width: 20, alignItems: 'center' },
  avatar: {
    width: 24,
    height: 24,
    alignItems: 'center',
    justifyContent: 'center',
    marginRight: 11,
  },
  engineIcon: { width: 24, height: 24 },
  tile: { width: 20, height: 20 },
  grok: { width: 20, height: 20, backgroundColor: '#141414', borderRadius: 5 },
  initial: {
    width: 20,
    lineHeight: 20,
    borderRadius: 5,
    overflow: 'hidden',
    textAlign: 'center',
    fontSize: 12,
    fontWeight: '600',
  },
  running: { width: 18, height: 18 },
  text: {
    flex: 1,
    minWidth: 0,
    gap: 4,
  },
  head: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
  },
  title: {
    flex: 1,
    minWidth: 0,
    fontSize: 14,
    lineHeight: 19,
  },
  unread: {
    width: 8,
    height: 8,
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
    lineHeight: 17,
  },
  time: {
    minHeight: 17,
    fontVariant: ['tabular-nums'],
    fontSize: 12,
    lineHeight: 17,
  },
})
