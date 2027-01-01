import { useEffect, useState } from 'react'
import { Animated, Pressable, StyleSheet, Text, TextInput, View } from 'react-native'
import {
  ChevronDown, Clock3, Bot, Ellipsis, FolderKanban, ListFilter, MessageSquareText, MessagesSquare, Monitor,
  Plus, Search, X, Settings, Columns3, List,
} from 'lucide-react-native'

import type { MyMode } from '@/lib/tree'
import { useTheme } from '@/lib/theme'

const tabs = [
  ['recent', '会话', MessagesSquare],
  ['assistant', '助理', Bot],
  ['workspace', '工作空间', FolderKanban],
] as const

export function ListTabs({ mode, setMode, bottom, unread, openSettings }: {
  mode: MyMode | 'assistant'; setMode: (mode: MyMode | 'assistant') => void; bottom: number; unread: number; openSettings: () => void
}) {
  const { c } = useTheme()
  const [more, setMore] = useState(false)
  const edge = Math.max(10, bottom)
  const surface = { borderColor: c.border, backgroundColor: c.surface }
  return (
    <View pointerEvents="box-none" style={[styles.dock, { paddingBottom: edge }, more && { marginTop: -150, paddingTop: 159 }]}>
      <View style={[styles.tabs, styles.raised, surface]} accessibilityRole="tablist">
        {tabs.map(([id, label, Icon]) => {
          const active = mode === id
          const color = active ? c.accent : c.text
          const count = id === 'recent' ? unread : 0
          return (
            <Pressable key={id} accessibilityRole="tab" accessibilityState={{ selected: active }}
              accessibilityLabel={count ? label + '，' + count + ' 条未读' : label}
              accessibilityHint={active && id !== 'assistant' ? '回到列表顶部' : undefined}
              onPress={() => { setMore(false); setMode(id) }}
              style={({ pressed }) => [styles.tab, { backgroundColor: pressed ? c.pressed : active ? c.tint : 'transparent' }]}>
              <View>
                <Icon size={21} strokeWidth={active ? 2 : 1.7} color={color} />
                {count > 0 ? (
                  <View style={[styles.unread, { backgroundColor: c.accent }]}>
                    <Text style={{ color: c.accentText, fontSize: 10, fontWeight: '700' }} maxFontSizeMultiplier={1.3}>
                      {count > 99 ? '99+' : count}
                    </Text>
                  </View>
                ) : null}
              </View>
              <Text style={{ color, fontSize: 12, fontWeight: active ? '600' : '500', textAlign: 'center' }}>{label}</Text>
            </Pressable>
          )
        })}
      </View>
      {more && <MoreActions bottom={edge} onBoard={() => { setMore(false); setMode('board') }}
        onSettings={() => { setMore(false); openSettings() }} />}
      <Pressable accessibilityRole="button" accessibilityLabel="更多" accessibilityState={{ expanded: more }}
        onPress={() => setMore(value => !value)}
        style={[styles.fanButton, styles.raised, surface, (more || mode === 'board') && { backgroundColor: c.tint }]}>
        {more ? <X size={20} color={c.accent} /> : <Ellipsis size={21} color={mode === 'board' ? c.accent : c.text} />}
        <Text style={{ fontSize: 12, color: mode === 'board' || more ? c.accent : c.text }}>{more ? '收起' : '更多'}</Text>
      </Pressable>
    </View>
  )
}

export function MoreActions({ bottom, onBoard, onSettings }: {
  bottom: number; onBoard: () => void; onSettings: () => void
}) {
  const { c } = useTheme()
  const [progress] = useState(() => new Animated.Value(0))
  useEffect(() => {
    const motion = Animated.timing(progress, { toValue: 1, duration: 180, useNativeDriver: true })
    motion.start()
    return () => motion.stop()
  }, [progress])
  return <>
    {([['看板', Columns3, onBoard, 84, 73], ['设置', Settings, onSettings, 12, 119]] as const)
      .map(([label, Icon, action, x, y]) => (
        <Animated.View key={label} style={{ position: 'absolute', bottom: bottom + y, right: 14 + x, opacity: progress,
          transform: [
            { translateX: progress.interpolate({ inputRange: [0, .5, 1], outputRange: [x, x / 2 + 12, 0] }) },
            { translateY: progress.interpolate({ inputRange: [0, 1], outputRange: [y, 0] }) },
          ] }}>
          <Pressable accessibilityRole="button" accessibilityLabel={label} onPress={action}
            style={({ pressed }) => [styles.fanButton, styles.raised, { backgroundColor: pressed ? c.tint : c.surface, borderColor: c.border }]}>
            <Icon size={21} color={c.accent} />
            <Text style={{ color: c.text, fontSize: 12 }}>{label}</Text>
          </Pressable>
        </Animated.View>
      ))}
  </>
}

export function BoardFilters({ workspace, time, open, columns, toggle }: {
  columns: boolean; toggle: () => void
  workspace?: string; time?: string; open: (group: 'workspace' | 'time') => void
}) {
  const { c } = useTheme()
  const filters = [
    ['workspace', FolderKanban, '工作空间', workspace, '全部工作空间'],
    ['time', Clock3, '更新时间', time, '不限时间'],
  ] as const
  return (
    <View style={styles.boardFilters}>
      {filters.map(([id, Icon, name, selected, fallback]) => (
        <Pressable key={id} accessibilityRole="button" accessibilityLabel={'筛选' + name + '，' + (selected || fallback)}
          accessibilityState={{ selected: !!selected }} onPress={() => open(id)}
          style={({ pressed }) => [styles.boardFilter, { backgroundColor: pressed ? c.pressed : selected ? c.tint : c.sidebar }]}>
          <Icon size={16} color={selected ? c.accent : c.muted} />
          <Text numberOfLines={1} style={{ color: selected ? c.accent : c.text, fontWeight: '500', flex: 1, fontSize: 14 }}>
            {selected || fallback}
          </Text>
          <ChevronDown size={14} color={selected ? c.accent : c.muted} />
        </Pressable>
      ))}
      <Pressable accessibilityRole="button" accessibilityLabel={columns ? '切换为列表' : '切换为看板'}
        style={[styles.circle, { borderColor: c.border }]} onPress={toggle}>
        {columns ? <List color={c.text} size={19} /> : <Columns3 color={c.text} size={19} />}
      </Pressable>
    </View>
  )
}

export function SearchScope({ messages, onChange }: { messages: boolean; onChange: (value: boolean) => void }) {
  const { c } = useTheme()
  return (
    <View style={{ flexDirection: 'row', marginHorizontal: 16, borderBottomWidth: StyleSheet.hairlineWidth, borderColor: c.border }}>
      {([['会话', MessagesSquare], ['消息内容', MessageSquareText]] as const).map(([label, Icon], index) => {
        const selected = messages === (index === 1)
        const color = selected ? c.accent : c.muted
        return (
          <Pressable key={label} accessibilityRole="tab" aria-selected={selected} onPress={() => onChange(index === 1)}
            style={{ flex: 1, minHeight: 44, flexDirection: 'row', alignItems: 'center', justifyContent: 'center',
              gap: 6, borderBottomWidth: 2, borderColor: selected ? c.accent : 'transparent' }}>
            <Icon size={16} color={color} />
            <Text style={{ fontSize: 14, fontWeight: selected ? '600' : '500', color }}>{label}</Text>
          </Pressable>
        )
      })}
    </View>
  )
}

export function ListToolbar({ machine, openMachines, filterCount, openFilters, openSearch, create,
  searching, messages, query, setQuery, closeSearch }: {
  machine: string; openMachines: () => void; filterCount: number; openFilters: () => void
  openSearch: () => void; create: () => void; searching: boolean
  messages?: boolean; query: string; setQuery: (text: string) => void; closeSearch: () => void
}) {
  const { c } = useTheme()
  const all = machine === 'all'
  const button = ({ pressed }: { pressed: boolean }) =>
    [styles.circle, { borderColor: c.border, backgroundColor: pressed ? c.pressed : c.surface }]
  return (
    <View style={styles.bar}>
      {searching ? (
        <View style={[styles.search, { backgroundColor: c.hover }]}>
          <Search size={18} color={c.muted} />
          <TextInput autoFocus value={query} onChangeText={setQuery} accessibilityLabel={messages ? '搜索消息内容' : '搜索会话'}
            placeholder={messages ? '搜索你和 Agent 的消息' : '搜索会话、项目或 Agent'} placeholderTextColor={c.muted}
            maxLength={128} autoCapitalize="none" autoCorrect={false} returnKeyType="search"
            style={[styles.input, { color: c.text }]} />
          {query ? <Pressable onPress={() => setQuery('')} accessibilityRole="button" accessibilityLabel="清除搜索"
            style={styles.action}><X size={17} color={c.muted} /></Pressable> : null}
        </View>
      ) : (
        <Pressable accessibilityRole="button" onPress={openMachines} style={styles.machine}
          accessibilityLabel={all ? '全部机器，切换机器' : '当前机器 ' + machine + '，切换机器'}>
          <View style={[styles.machineIcon, { backgroundColor: c.tint }]}>
            <Monitor size={19} color={c.accent} />
          </View>
          <Text numberOfLines={1} style={{ color: c.text, fontSize: 15, fontWeight: '600', flexShrink: 1 }}>{all ? '全部机器' : machine}</Text>
          <ChevronDown size={14} color={c.muted} />
        </Pressable>
      )}
      <Pressable accessibilityRole="button" accessibilityLabel={filterCount ? '筛选，已选 ' + filterCount + ' 项' : '筛选'}
        onPress={openFilters} style={button}>
        <ListFilter size={20} color={filterCount ? c.accent : c.muted} />
        {filterCount > 0 ? <View style={[styles.dot, { backgroundColor: c.accent }]} /> : null}
      </Pressable>
      {searching ? (
        <Pressable accessibilityRole="button" accessibilityLabel="退出搜索" onPress={closeSearch} style={styles.action}>
          <Text style={{ color: c.accent, fontSize: 15 }}>取消</Text>
        </Pressable>
      ) : (
        <>
          <Pressable accessibilityRole="button" accessibilityLabel="搜索会话" onPress={openSearch} style={button}>
            <Search size={20} color={c.muted} />
          </Pressable>
          <Pressable accessibilityRole="button" accessibilityLabel="新建会话" onPress={create} style={button}>
            <Plus size={23} color={c.text} strokeWidth={1.8} />
          </Pressable>
        </>
      )}
    </View>
  )
}

const styles = StyleSheet.create({
  boardFilters: { flexDirection: 'row', gap: 8, paddingHorizontal: 16, paddingVertical: 3 },
  boardFilter: { flex: 1, minWidth: 0, minHeight: 44, borderRadius: 13, paddingHorizontal: 11, gap: 7, flexDirection: 'row', alignItems: 'center' },
  bar: { flexDirection: 'row', alignItems: 'center', gap: 7, paddingHorizontal: 14, paddingVertical: 7 },
  machine: { flex: 1, minWidth: 0, minHeight: 44, flexDirection: 'row', alignItems: 'center', gap: 6 },
  machineIcon: { width: 36, height: 36, borderRadius: 18, alignItems: 'center', justifyContent: 'center' },
  search: { flex: 1, minWidth: 0, flexDirection: 'row', alignItems: 'center', gap: 7, paddingLeft: 12, borderRadius: 22 },
  input: { flex: 1, minWidth: 0, minHeight: 44, fontSize: 15, paddingVertical: 6 },
  action: { minWidth: 44, minHeight: 44, alignItems: 'center', justifyContent: 'center' },
  circle: { width: 44, height: 44, borderRadius: 22, borderWidth: 1, alignItems: 'center', justifyContent: 'center' },
  dot: { width: 7, height: 7, borderRadius: 4, position: 'absolute', top: 6, right: 6 },
  fanButton: { width: 62, height: 62, borderRadius: 31, gap: 3, alignItems: 'center', justifyContent: 'center' },
  dock: { flexDirection: 'row', alignItems: 'center', gap: 10, paddingHorizontal: 14, paddingTop: 9 },
  raised: { borderWidth: 1, shadowColor: '#101820', shadowOpacity: 0.1, shadowRadius: 10, shadowOffset: { width: 0, height: 3 }, elevation: 4 },
  tabs: { flex: 1, flexDirection: 'row', borderRadius: 36, padding: 4 },
  tab: { minWidth: 44, minHeight: 52, flex: 1, justifyContent: 'center', alignItems: 'center', gap: 3, borderRadius: 30, paddingVertical: 4 },
  unread: { position: 'absolute', left: 14, top: -5, borderRadius: 12, minWidth: 17, minHeight: 17, paddingHorizontal: 4, alignItems: 'center', justifyContent: 'center' },
})
