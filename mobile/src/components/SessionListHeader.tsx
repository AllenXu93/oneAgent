import { Pressable, StyleSheet, Text, TextInput, View } from 'react-native'
import { Search, SlidersHorizontal, Star, X } from 'lucide-react-native'

import type { ListStatus } from '@/lib/format'
import { radius, useTheme } from '@/lib/theme'
import type { MyMode } from '@/lib/tree'
import { StatusDot } from './StatusDot'

export const summaryStatuses = ['待回答', '运行中'] as const

interface Props {
  loading: boolean
  summary: number[]
  statusChoices: ListStatus[]
  selectStatus: (status: ListStatus) => void
  query: string
  setQuery: (query: string) => void
  mode: MyMode
  setMode: (mode: MyMode) => void
  followedOnly: boolean
  toggleFollowed: () => void
  filterCount: number
  openFilters: () => void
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
  loading, summary, statusChoices, selectStatus, query, setQuery, mode, setMode,
  followedOnly, toggleFollowed, filterCount, openFilters, unreadCount, unreadOnly,
  toggleUnread, resultCount, searching, filtering, clearConditions, reconnecting, error,
}: Props) {
  const { c } = useTheme()
  return (
    <View style={styles.listHeader}>
      <View style={[styles.summary, { backgroundColor: c.canvas, borderColor: c.border }]}>
        {summaryStatuses.map((status, index) => {
          const selected = statusChoices.includes(status)
          const count = summary[index]
          return (
            <Pressable
              key={status}
              onPress={() => selectStatus(status)}
              accessibilityRole="button"
              accessibilityLabel={loading ? status : `${status}，${count} 条会话`}
              accessibilityState={{ selected }}
              style={({ pressed }) => [
                styles.summaryItem,
                index > 0 && styles.summaryDivider,
                { backgroundColor: selected ? c.pressed : pressed ? c.hover : 'transparent', borderColor: c.border },
              ]}
            >
              <StatusDot tone={status === '待回答' ? 'wait' : 'run'} size={7} c={c} />
              <Text style={[styles.controlLabel, styles.summaryLabel, { color: selected ? c.text : c.muted, fontWeight: selected ? '600' : '400' }]}>
                {status}
              </Text>
              <Text style={[styles.summaryCount, { color: c.text }]} numberOfLines={1}>
                {loading ? '—' : count}
              </Text>
            </Pressable>
          )
        })}
      </View>

      <View style={[styles.search, { backgroundColor: c.canvas, borderColor: c.border }]}>
        <Search size={17} color={c.muted} strokeWidth={1.8} />
        <TextInput
          value={query}
          onChangeText={setQuery}
          accessibilityLabel="搜索会话"
          placeholder="搜索标题、目录、项目或 Agent"
          placeholderTextColor={c.muted}
          maxLength={128}
          autoCapitalize="none"
          autoCorrect={false}
          returnKeyType="search"
          style={[styles.searchInput, { color: c.text }]}
        />
        {query.length > 0 ? (
          <Pressable onPress={() => setQuery('')} accessibilityRole="button" accessibilityLabel="清除搜索"
            style={styles.iconButton}>
            <X size={16} color={c.muted} strokeWidth={1.8} />
          </Pressable>
        ) : null}
      </View>

      <View style={styles.controls}>
        {query.trim() ? (
          <Text style={[styles.searchTitle, { color: c.text }]}>搜索结果</Text>
        ) : (
          <View style={[styles.viewOptions, { backgroundColor: c.hover }]}>
            <HeaderControl label="最近" active={mode === 'recent'} segment onPress={() => setMode('recent')} />
            <HeaderControl label="工作空间" active={mode === 'workspace'} segment onPress={() => setMode('workspace')} />
          </View>
        )}
        <HeaderControl icon={Star} label="关注" active={followedOnly} onPress={toggleFollowed} />
        <HeaderControl icon={SlidersHorizontal} label={filterCount ? `筛选 ${filterCount}` : '筛选'}
          active={filterCount > 0} onPress={openFilters} />
      </View>

      {!loading && (resultCount > 0 || filtering || unreadCount > 0) ? (
        <View style={[styles.results, { borderColor: c.border }]}>
          <Text style={[styles.resultsCount, { color: c.muted }]}>
            {searching ? '正在搜索…' : `${resultCount} 条会话`}
          </Text>
          {unreadCount > 0 || unreadOnly ? (
            <HeaderControl label={`未读 ${unreadCount}`} active={unreadOnly}
              onPress={toggleUnread} />
          ) : null}
          {filtering && (resultCount > 0 || searching || error) ? (
            <Pressable onPress={clearConditions} accessibilityRole="button" style={styles.textButton}>
              <Text style={[styles.controlLabel, { color: c.text }]}>清除条件</Text>
            </Pressable>
          ) : null}
        </View>
      ) : null}

      {reconnecting ? (
        <Text accessibilityLiveRegion="polite" style={[styles.reconnect, { color: c.muted }]}>实时连接重连中…</Text>
      ) : null}
      {error && resultCount > 0 ? (
        <Text accessibilityLiveRegion="polite" style={[styles.banner, { color: c.danger, backgroundColor: c.canvas }]}>
          {error}
        </Text>
      ) : null}
    </View>
  )
}

function HeaderControl({
  icon: Icon,
  label,
  active,
  segment,
  onPress,
}: {
  icon?: typeof Star
  label: string
  active: boolean
  segment?: boolean
  onPress: () => void
}) {
  const { c } = useTheme()
  const color = active && !segment ? c.accentText : c.text
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      accessibilityLabel={label}
      accessibilityState={{ selected: active }}
      style={({ pressed }) => [
        styles.control,
        segment && styles.segment,
        {
          borderColor: segment ? 'transparent' : active ? c.accent : c.border,
          backgroundColor: active ? (segment ? c.canvas : c.accent) : pressed ? c.pressed : 'transparent',
        },
      ]}
    >
      {Icon ? <Icon size={15} color={active ? color : c.muted} strokeWidth={1.8} /> : null}
      <Text style={[styles.controlLabel, { color, fontWeight: active ? '600' : '500' }]}>{label}</Text>
    </Pressable>
  )
}

const styles = StyleSheet.create({
  iconButton: {
    width: 44,
    minHeight: 44,
    borderRadius: radius,
    alignItems: 'center',
    justifyContent: 'center',
  },
  listHeader: {
    paddingHorizontal: 16,
    gap: 8,
    paddingBottom: 4,
  },
  summary: {
    flexDirection: 'row',
    borderRadius: radius,
    borderWidth: StyleSheet.hairlineWidth,
    overflow: 'hidden',
  },
  summaryItem: {
    flex: 1,
    minHeight: 44,
    paddingHorizontal: 10,
    paddingVertical: 6,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
  },
  summaryDivider: {
    borderLeftWidth: StyleSheet.hairlineWidth,
  },
  summaryLabel: { flexShrink: 1 },
  summaryCount: {
    marginLeft: 'auto',
    flexShrink: 1,
    fontSize: 16,
    fontVariant: ['tabular-nums'],
    fontWeight: '600',
  },
  search: {
    flexDirection: 'row',
    alignItems: 'center',
    minHeight: 44,
    gap: 8,
    paddingLeft: 12,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
  },
  searchInput: {
    flex: 1,
    minWidth: 0,
    minHeight: 44,
    fontSize: 14,
    paddingVertical: 5,
  },
  controls: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    alignItems: 'center',
    gap: 6,
  },
  viewOptions: {
    flexDirection: 'row',
    padding: 2,
    borderRadius: radius,
  },
  control: {
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'center',
    minHeight: 44,
    minWidth: 44,
    gap: 5,
    paddingHorizontal: 8,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
  },
  segment: {
    minHeight: 44,
    borderRadius: radius - 2,
  },
  controlLabel: {
    fontSize: 13,
  },
  results: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    alignItems: 'center',
    gap: 6,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  resultsCount: {
    flex: 1,
    minWidth: 72,
    fontSize: 12,
    paddingVertical: 6,
  },
  textButton: {
    minHeight: 44,
    justifyContent: 'center',
    paddingHorizontal: 6,
  },
  reconnect: {
    fontSize: 12,
    paddingBottom: 4,
  },
  banner: {
    paddingHorizontal: 12,
    paddingVertical: 8,
    borderRadius: 8,
    fontSize: 12,
    overflow: 'hidden',
  },
  searchTitle: { flex: 1, fontSize: 15, fontWeight: '600', minWidth: 80 },
})
