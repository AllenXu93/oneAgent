import { Pressable, ScrollView, StyleSheet, Text, View } from 'react-native'
import { Star } from 'lucide-react-native'

import type { ListStatus } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { StatusDot } from './StatusDot'

export const summaryStatuses = ['待回答', '运行中'] as const

interface Props {
  loading: boolean
  summary: number[]
  statusChoices: ListStatus[]
  selectStatus: (status: ListStatus) => void
  messages?: boolean
  query: string
  followedOnly: boolean
  toggleFollowed: () => void
  unreadCount: number
  unreadOnly: boolean
  toggleUnread: () => void
  resultCount: number
  searching: boolean
  filtering: boolean
  clearConditions: () => void
  reconnecting: boolean
  error?: string
}

export function SessionListHeader({
  loading, summary, statusChoices, selectStatus, query, messages,
  followedOnly, toggleFollowed, unreadCount, unreadOnly,
  toggleUnread, resultCount, searching, filtering, clearConditions, reconnecting, error,
}: Props) {
  const { c } = useTheme()
  return (
    <View style={styles.listHeader}>
      <ScrollView horizontal showsHorizontalScrollIndicator={false} keyboardShouldPersistTaps="handled"
        contentContainerStyle={styles.quick}>
        {summaryStatuses.map((label, index) => (
          <Quick key={label} label={label} count={loading ? undefined : summary[index]}
            active={statusChoices.includes(label)} onPress={() => selectStatus(label)} />
        ))}
        <Quick label="未读" count={loading ? undefined : unreadCount} active={unreadOnly} onPress={toggleUnread} />
        <Quick label="关注" active={followedOnly} onPress={toggleFollowed} />
      </ScrollView>
      {filtering || searching ? (
        <View style={styles.scope}>
          <Text numberOfLines={1} style={{ color: c.muted, fontSize: 12, flex: 1, textAlign: 'left' }}>
            {loading ? '加载中…' : searching ? '正在搜索…' : `${query.trim() ? '匹配 ' : ''}${resultCount} 条${messages ? '消息' : '会话'}`}
          </Text>
          {filtering && (resultCount > 0 || searching || error) ? (
            <Pressable onPress={clearConditions} accessibilityRole="button" style={styles.reset}>
              <Text style={{ color: c.accent, fontSize: 13, fontWeight: '600' }}>清除条件</Text>
            </Pressable>
          ) : null}
        </View>
      ) : null}
      {reconnecting ? <Text accessibilityLiveRegion="polite" style={[styles.note, { color: c.muted }]}>实时连接重连中…</Text> : null}
      {error && resultCount > 0 ? <Text accessibilityLiveRegion="polite" style={[styles.note, { color: c.danger }]}>{error}</Text> : null}
    </View>
  )
}

function Quick({ label, count, active, onPress }: {
  label: string; count?: number; active: boolean; onPress: () => void
}) {
  const { c } = useTheme()
  return (
    <Pressable accessibilityRole="button" accessibilityState={{ selected: active }}
      accessibilityLabel={count == null ? label : `${label}，${count} 条会话`}
      style={styles.touch} onPress={onPress}>
      {({ pressed }) => (
        <View style={[styles.chip, { backgroundColor: active ? c.tint : pressed ? c.pressed : c.hover }]}>
          {label === '关注' ? <Star size={14} color={active ? c.accent : c.muted} fill={active ? c.accent : 'transparent'} /> :
            <StatusDot c={c} size={7} tone={label === '待回答' ? 'wait' : label === '运行中' ? 'run' : 'ok'} />}
          <Text style={[styles.chipLabel, { color: active ? c.accent : c.text }]}>
            {count == null ? label : `${label} ${count}`}
          </Text>
        </View>
      )}
    </Pressable>
  )
}

const styles = StyleSheet.create({
  listHeader: { paddingTop: 2 },
  quick: { paddingHorizontal: 16, gap: 5, paddingTop: 5, flexGrow: 1 },
  touch: { minHeight: 44, minWidth: 44, justifyContent: 'center', flexGrow: 1 },
  chip: { borderRadius: 16, flexDirection: 'row', alignItems: 'center', justifyContent: 'center', gap: 4, paddingVertical: 7, paddingHorizontal: 7 },
  chipLabel: { fontSize: 13, fontWeight: '500', fontVariant: ['tabular-nums'] },
  scope: { flexDirection: 'row', alignItems: 'center', gap: 10, marginHorizontal: 16 },
  reset: { minHeight: 44, justifyContent: 'center' },
  note: { fontSize: 13, paddingHorizontal: 16, paddingVertical: 6 },
})
