import { useCallback, useEffect, useMemo, useState } from 'react'
import {
  ActivityIndicator,
  Alert,
  FlatList,
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native'
import { Redirect, router, useFocusEffect } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import {
  Archive,
  ChevronRight,
  Folder,
  FolderOpen,
  Layers,
  Plus,
  Search,
  Settings,
  SlidersHorizontal,
  Star,
} from 'lucide-react-native'

import { MenuRow, Sheet, SheetSection } from '@/components/Sheet'
import { Segmented } from '@/components/Segmented'
import { SessionRow } from '@/components/SessionRow'
import { SwipeRow } from '@/components/SwipeRow'
import { ApiError, api, errorMessage, type Session } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { hapticLight } from '@/lib/haptics'
import { readFollows, writeFollows } from '@/lib/follows'
import {
  isLive,
  title,
  windowCutoff,
  windowLabel,
  windows,
  type Window,
} from '@/lib/format'
import { useGatewayFeed } from '@/lib/gatewayStream'
import {
  initializeRead,
  loadRead,
  unreadConversations,
  unreadSessions,
  type ReadState,
} from '@/lib/unread'
import {
  activityRows,
  directoryRows,
  matchesSession,
  toggle,
  withAncestors,
  workspaceRows,
  type ListRow,
  type MyMode,
} from '@/lib/tree'
import { applyTitles, loadTitles } from '@/lib/titles'
import { radius, useTheme } from '@/lib/theme'

const noSessions: Session[] = []

// The phone follows the desktop's views: 关注 is the activity window plus
// followed rows, 目录 nests sessions under their working directory, and
// 工作空间 groups them by the server workspace that spans machines. Every
// branch opens and closes, as in the desktop sidebar. Only the folders that
// hold the newest few sessions start open, so the ones below them stay in view.
export default function SessionListScreen() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { gateway, token, signOut } = useAuth()

  const { list, groups, error: feedError, refresh, connected } = useGatewayFeed()
  const [titles, setTitles] = useState<Record<string, string>>({})
  const sessions = useMemo(
    () => applyTitles(list?.sessions ?? noSessions, titles),
    [list, titles],
  )
  const total = list?.total ?? 0
  const loading = list === null && !feedError
  const [refreshing, setRefreshing] = useState(false)
  const [actionError, setError] = useState('')
  const error = actionError || feedError
  const [query, setQuery] = useState('')
  const [machine, setMachine] = useState('all')
  const [engine, setEngine] = useState('all')
  const [mode, setMode] = useState<MyMode>('follow')
  const [windowChoice, setWindowChoice] = useState<Window>('1d')
  const [activeOnly, setActiveOnly] = useState(false)
  const [filterOpen, setFilterOpen] = useState(false)
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})
  // showAll is a branch whose sessions past the first few the user asked to see.
  const [showAll, setShowAll] = useState<Record<string, boolean>>({})
  const [followed, setFollowed] = useState<Set<string>>(() => new Set())
  // One row at a time shows its swipe actions, as in the phone's own lists.
  const [openRow, setOpenRow] = useState<string | null>(null)
  const [read, setRead] = useState<ReadState | null>(null)
  const [unreadOnly, setUnreadOnly] = useState(false)
  // Render stays pure: the clock advances when a push lands, not mid-render.
  const [now, setNow] = useState(() => Date.now())

  const load = useCallback(async (mode: 'initial' | 'refresh') => {
    setError('')
    if (mode === 'refresh') setRefreshing(true)
    try {
      await refresh()
    } finally {
      setRefreshing(false)
    }
  }, [refresh])

  useEffect(() => {
    if (!list) return
    const at = Date.now()
    void initializeRead(list.sessions, at).then((next) => {
      if (next) setRead(next)
    })
  }, [list])

  const [focused, setFocused] = useState(false)
  useFocusEffect(
    useCallback(() => {
      setFocused(true)
      setNow(Date.now())
      void readFollows().then(setFollowed)
      // Returning from a conversation brings its new read mark and any title
      // chosen there with it.
      void loadRead().then(setRead)
      void loadTitles().then(setTitles)
      return () => setFocused(false)
    }, []),
  )

  // The pushes stop when nothing changes, so advance the clock that the
  // relative times and the activity window read. This touches no network.
  useEffect(() => {
    if (!focused) return
    const tick = setInterval(() => setNow(Date.now()), 60000)
    return () => clearInterval(tick)
  }, [focused])

  // Losing the socket is not an outage — HTTP polling still refreshes the
  // list — so the banner names a reconnection, not being offline. A brief
  // drop on launch or resume is not worth naming.
  const [reconnecting, setReconnecting] = useState(false)
  useEffect(() => {
    const timer = setTimeout(() => setReconnecting(!connected && focused), 3000)
    return () => clearTimeout(timer)
  }, [connected, focused])

  const sessionKey = useCallback(
    (session: Session) => `${session.machine}:${session.engine}:${session.native_id}`,
    [],
  )

  const toggleFollow = useCallback(
    (session: Session) => {
      const key = sessionKey(session)
      setFollowed((current) => {
        const next = new Set(current)
        if (next.has(key)) {
          next.delete(key)
        } else {
          next.add(key)
        }
        void writeFollows(next)
        return next
      })
    },
    [sessionKey],
  )

  // Archiving is a command to the machine that owns the session. The feed
  // owns the list, so re-read it once the machine has taken the row.
  const archive = useCallback(
    async (session: Session) => {
      if (!token) return
      try {
        await api.archive(gateway, token, session, true)
        setError('')
        await refresh()
      } catch (caught) {
        if (caught instanceof ApiError && caught.status === 401) void signOut()
        setError(errorMessage(caught))
      }
    },
    [gateway, token, signOut, refresh],
  )

  // A swipe is easy to trigger by accident, so archiving asks first.
  const confirmArchive = useCallback(
    (session: Session) => {
      Alert.alert(
        '归档会话？',
        '从列表移出，记录仍然保留。',
        [
          { text: '返回', style: 'cancel' },
          {
            text: '归档',
            style: 'destructive',
            onPress: () => {
              hapticLight()
              void archive(session)
            },
          },
        ],
      )
    },
    [archive],
  )

  const machines = useMemo(
    () => Array.from(new Set(sessions.map((session) => session.machine))).sort(),
    [sessions],
  )

  const engines = useMemo(
    () => Array.from(new Set(sessions.map((session) => session.engine).filter(Boolean))).sort(),
    [sessions],
  )

  const unread = useMemo(() => unreadSessions(sessions, read), [sessions, read])
  const unreadCount = useMemo(
    () => unreadConversations(sessions, unread),
    [sessions, unread],
  )

  const selection = useMemo(() => {
    const cutoff = now ? windowCutoff(windowChoice, now) : 0
    const eligible = sessions.filter((session) => {
      if (machine !== 'all' && session.machine !== machine) return false
      if (engine !== 'all' && session.engine !== engine) return false
      return true
    })
    const direct = eligible.filter((session) => {
      // An unread row is worth seeing even when it has fallen out of the
      // window; the desktop's unread panel ignores the range for the same
      // reason. Looking only at unread also overrides 只看活跃, which a
      // finished turn can never satisfy.
      if (unreadOnly) {
        if (!unread.has(sessionKey(session))) return false
      } else if (mode === 'follow') {
        // A followed row outlives the window; an old status alone does not.
        // This is the desktop's rule, so a session whose file stopped moving
        // does not sit in 关注 forever.
        if (cutoff) {
          const updated = Date.parse(session.updated_at)
          const recent = Number.isFinite(updated) && updated >= cutoff
          if (!recent && !followed.has(sessionKey(session))) return false
        }
      } else if (activeOnly && !isLive(session)) {
        return false
      }
      return matchesSession(session, query)
    })
    return {
      rows: withAncestors(direct, eligible),
      matches: new Set(direct.map(sessionKey)),
    }
  }, [
    sessions,
    query,
    machine,
    engine,
    mode,
    windowChoice,
    activeOnly,
    now,
    followed,
    unreadOnly,
    unread,
    sessionKey,
  ])

  const filtered = selection.rows
  // Explicit filters reveal the matching child through folded ancestors, but
  // never overwrite the disclosure choices restored when the filter clears.
  const reveal = query.trim() || unreadOnly || (mode !== 'follow' && activeOnly)
    ? selection.matches
    : undefined

  const rows = useMemo<ListRow[]>(() => {
    switch (mode) {
      case 'workspace':
        return workspaceRows(groups, filtered, expanded, reveal, showAll)
      case 'directory':
        return directoryRows(filtered, expanded, 0, reveal, showAll)
      default:
        return activityRows(filtered, groups, expanded, reveal, showAll)
    }
  }, [mode, groups, filtered, expanded, reveal, showAll])

  const toggleAgents = useCallback((session: Session) => {
    setExpanded((current) => toggle(current, `session:${sessionKey(session)}`, false))
  }, [sessionKey])

  const open = useCallback((session: Session) => {
    router.push({
      pathname: '/session',
      params: {
        machine: session.machine,
        engine: session.engine,
        native_id: session.native_id,
        title: title(session),
      },
    })
  }, [])

  if (!token) return <Redirect href="/settings" />

  const filtering =
    query.trim() !== '' ||
    machine !== 'all' ||
    engine !== 'all' ||
    unreadOnly ||
    (mode !== 'follow' && activeOnly)

  return (
    <View style={[styles.screen, { backgroundColor: c.sidebar }]}>
      <View style={{ paddingTop: insets.top }}>
        {/* No brand block: the list starts at the search field. The settings
            button rides along with it, so the chrome is one row shorter. */}
        <View style={styles.searchRow}>
          <View
            style={[
              styles.search,
              { backgroundColor: c.canvas, borderColor: c.border },
            ]}
          >
            <Search size={15} color={c.muted} strokeWidth={1.8} />
            <TextInput
              value={query}
              onChangeText={setQuery}
              placeholder="搜索标题、目录、项目或 Agent"
              placeholderTextColor={c.muted}
              autoCapitalize="none"
              autoCorrect={false}
              clearButtonMode="while-editing"
              style={[styles.searchInput, { color: c.text }]}
            />
          </View>
          <Pressable
            onPress={() => router.push('/settings')}
            accessibilityRole="button"
            accessibilityLabel="设置"
            style={({ pressed }) => [
              styles.iconButton,
              { backgroundColor: pressed ? c.hover : 'transparent' },
            ]}
          >
            <Settings size={19} color={c.text} strokeWidth={1.7} />
          </Pressable>
        </View>

        <View style={styles.tabsRow}>
          <Segmented
            value={mode}
            onChange={setMode}
            options={[
              { value: 'follow', label: '关注' },
              { value: 'directory', label: '目录' },
              { value: 'workspace', label: '工作空间' },
            ]}
          />
          <View style={styles.tabsTail}>
            {unreadCount > 0 || unreadOnly ? (
              // The desktop keeps unread in its own panel; a phone header has
              // no room for one, so the count doubles as the filter.
              <Pressable
                onPress={() => setUnreadOnly((value) => !value)}
                accessibilityRole="button"
                accessibilityState={{ selected: unreadOnly }}
                accessibilityLabel={unreadOnly ? '显示全部会话' : `只看未读，${unreadCount} 条`}
                style={({ pressed }) => [
                  styles.unreadPill,
                  {
                    borderColor: unreadOnly ? c.accent : c.border,
                    backgroundColor: unreadOnly ? c.accent : pressed ? c.hover : 'transparent',
                  },
                ]}
              >
                <View
                  style={[
                    styles.unreadDot,
                    { backgroundColor: unreadOnly ? c.accentText : c.accent },
                  ]}
                />
                <Text
                  style={{ fontSize: 12, color: unreadOnly ? c.accentText : c.text }}
                >
                  未读 {unreadCount}
                </Text>
              </Pressable>
            ) : (
              <Text style={[styles.count, { color: c.muted }]}>
                {selection.matches.size} / {sessions.length}
              </Text>
            )}
            <Pressable
              onPress={() => setFilterOpen(true)}
              accessibilityRole="button"
              accessibilityLabel="筛选"
              style={({ pressed }) => [
                styles.filterButton,
                {
                  borderColor: c.border,
                  backgroundColor: pressed ? c.hover : 'transparent',
                },
              ]}
            >
              <SlidersHorizontal size={12} color={c.muted} strokeWidth={1.8} />
              <Text style={{ color: c.muted, fontSize: 12 }}>{windowLabel(windowChoice)}</Text>
            </Pressable>
          </View>
        </View>

        {/* A single machine needs no chooser; the row only appears when there
            is a choice to make or a machine filter to clear. */}
        {machines.length > 1 || machine !== 'all' ? (
          <ScrollView
            horizontal
            showsHorizontalScrollIndicator={false}
            contentContainerStyle={styles.chips}
          >
            <Chip label="全部机器" active={machine === 'all'} onPress={() => setMachine('all')} />
            {machines.map((name) => (
              <Chip
                key={name}
                label={name}
                active={machine === name}
                onPress={() => setMachine(name)}
              />
            ))}
          </ScrollView>
        ) : null}

        {reconnecting && !connected ? (
          <Text style={[styles.reconnect, { color: c.muted }]}>实时连接重连中…</Text>
        ) : null}
      </View>

      <FlatList
        data={rows}
        keyExtractor={(item) => item.key}
        renderItem={({ item }) => {
          if (item.kind === 'dir') {
            return (
              <BranchRow
                row={item}
                open={item.expanded}
                onPress={() => setExpanded((current) => ({ ...current, [item.key]: !item.expanded }))}
              />
            )
          }
          if (item.kind === 'more') {
            return (
              <Pressable
                onPress={() =>
                  setShowAll((current) => ({ ...current, [item.branch ?? '']: true }))
                }
                accessibilityRole="button"
                accessibilityLabel={item.name}
                style={({ pressed }) => [
                  styles.moreRow,
                  {
                    paddingLeft: 16 + item.depth * 14,
                    backgroundColor: pressed ? c.hover : 'transparent',
                  },
                ]}
              >
                <Text style={[styles.moreLabel, { color: c.muted }]}>{item.name}</Text>
              </Pressable>
            )
          }
          const session = item.session
          if (!session) return null
          const key = sessionKey(session)
          const isFollowed = followed.has(key)
          return (
            <SwipeRow
              open={openRow === item.key}
              onOpenChange={(next) =>
                setOpenRow((current) =>
                  next ? item.key : current === item.key ? null : current,
                )
              }
              actions={[
                {
                  key: 'favorite',
                  label: isFollowed ? '取消收藏' : '收藏',
                  icon: (
                    <Star
                      size={17}
                      color={c.sidebar}
                      fill={isFollowed ? c.sidebar : 'transparent'}
                      strokeWidth={1.8}
                    />
                  ),
                  background: c.warning,
                  foreground: c.sidebar,
                  onPress: () => toggleFollow(session),
                },
                {
                  key: 'archive',
                  label: '归档',
                  icon: <Archive size={17} color={c.sidebar} strokeWidth={1.8} />,
                  background: c.muted,
                  foreground: c.sidebar,
                  onPress: () => confirmArchive(session),
                },
              ]}
            >
              <SessionRow
                session={session}
                label={item.name}
                childCount={item.childCount}
                expanded={item.expanded}
                forcedOpen={item.forcedOpen}
                depth={item.depth}
                unread={unread.has(key)}
                followed={isFollowed}
                onFollow={toggleFollow}
                onToggle={toggleAgents}
                onPress={open}
              />
            </SwipeRow>
          )
        }}
        ListHeaderComponent={
          error && sessions.length > 0 ? (
            <Text style={[styles.banner, { color: c.danger, backgroundColor: c.canvas }]}>
              {error}
            </Text>
          ) : undefined
        }
        ListEmptyComponent={
          loading ? (
            <ActivityIndicator style={{ marginTop: 48 }} color={c.muted} />
          ) : error ? (
            <View style={styles.empty}>
              <Text style={[styles.emptyText, { color: c.danger }]}>{error}</Text>
              <Pressable
                onPress={() => void load('initial')}
                style={[styles.retry, { borderColor: c.border }]}
              >
                <Text style={{ color: c.text, fontSize: 13 }}>重试</Text>
              </Pressable>
            </View>
          ) : (
            <Text style={[styles.emptyText, { color: c.muted, marginTop: 48 }]}>
              {unreadOnly
                ? '没有未读会话'
                : filtering
                ? '没有匹配的会话'
                : mode === 'follow'
                  ? `${windowLabel(windowChoice)}内没有会话，关注一个会话可以常驻这里`
                  : mode === 'workspace'
                    ? '还没有工作空间会话'
                    : '还没有会话'}
            </Text>
          )
        }
        ListFooterComponent={
          total > sessions.length ? (
            <Text style={[styles.more, { color: c.muted }]}>
              仅显示最近 {sessions.length} 条，共 {total} 条
            </Text>
          ) : undefined
        }
        refreshControl={
          <RefreshControl
            refreshing={refreshing}
            onRefresh={() => void load('refresh')}
            tintColor={c.muted}
          />
        }
        contentContainerStyle={{ paddingBottom: insets.bottom + 96 }}
      />

      <Pressable
        onPress={() => router.push('/new')}
        accessibilityRole="button"
        accessibilityLabel="新建会话"
        style={({ pressed }) => [
          styles.fab,
          {
            backgroundColor: c.accent,
            bottom: insets.bottom + 20,
            opacity: pressed ? 0.86 : 1,
          },
        ]}
      >
        <Plus size={24} color={c.accentText} strokeWidth={2.1} />
      </Pressable>

      <Sheet visible={filterOpen} onClose={() => setFilterOpen(false)} title="筛选">
        <ScrollView style={{ maxHeight: 520 }} contentContainerStyle={{ paddingBottom: 4 }}>
          <Text style={[styles.sheetLabel, { color: c.muted }]}>时间窗口</Text>
          <SheetSection>
            {windows.map((item) => (
              <MenuRow
                key={item.value}
                label={item.label}
                selected={windowChoice === item.value}
                onPress={() => setWindowChoice(item.value)}
              />
            ))}
          </SheetSection>

          <Text style={[styles.sheetLabel, { color: c.muted }]}>引擎</Text>
          <SheetSection>
            <MenuRow
              label="全部引擎"
              selected={engine === 'all'}
              onPress={() => setEngine('all')}
            />
            {engines.map((item) => (
              <MenuRow
                key={item}
                label={item}
                selected={engine === item}
                onPress={() => setEngine(item)}
              />
            ))}
          </SheetSection>

          <Text style={[styles.sheetLabel, { color: c.muted }]}>显示</Text>
          <SheetSection>
            <MenuRow
              label="只看未读"
              detail="上次打开之后又有变化的会话，不受时间窗口限制"
              selected={unreadOnly}
              toggle
              onPress={() => setUnreadOnly((value) => !value)}
            />
            <MenuRow
              label="只看活跃"
              detail="运行中，或停下来等待回答"
              selected={activeOnly}
              toggle
              onPress={() => setActiveOnly((value) => !value)}
            />
          </SheetSection>
        </ScrollView>
        <Pressable
          onPress={() => setFilterOpen(false)}
          accessibilityRole="button"
          style={({ pressed }) => [
            styles.sheetDone,
            { backgroundColor: c.accent, opacity: pressed ? 0.82 : 1 },
          ]}
        >
          <Text style={{ color: c.accentText, fontSize: 15, fontWeight: '600' }}>完成</Text>
        </Pressable>
      </Sheet>
    </View>
  )
}

function BranchRow({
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
      accessibilityHint={row.forcedOpen ? '筛选结果的祖先已展开' : row.path}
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

function Chip({ label, active, onPress }: { label: string; active: boolean; onPress: () => void }) {
  const { c } = useTheme()
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      style={{
        minWidth: 44,
        minHeight: 44,
        alignItems: 'center',
        justifyContent: 'center',
        paddingHorizontal: 11,
        paddingVertical: 5,
        borderRadius: 14,
        borderWidth: 1,
        borderColor: active ? c.accent : c.border,
        backgroundColor: active ? c.accent : 'transparent',
      }}
    >
      <Text style={{ fontSize: 12, color: active ? c.accentText : c.muted }}>{label}</Text>
    </Pressable>
  )
}

const styles = StyleSheet.create({
  screen: {
    flex: 1,
  },
  searchRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 16,
    paddingTop: 8,
  },
  iconButton: {
    width: 44,
    height: 44,
    borderRadius: 22,
    alignItems: 'center',
    justifyContent: 'center',
  },
  search: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    height: 38,
    paddingHorizontal: 11,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
  },
  searchInput: {
    flex: 1,
    fontSize: 14,
    paddingVertical: 0,
  },
  tabsRow: {
    flexDirection: 'row',
    flexWrap: 'wrap',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 16,
    marginTop: 12,
  },
  tabsTail: {
    marginLeft: 'auto',
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'flex-end',
    gap: 6,
  },
  count: {
    fontSize: 12,
  },
  unreadPill: {
    flexDirection: 'row',
    alignItems: 'center',
    minHeight: 44,
    gap: 5,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 12,
    paddingHorizontal: 8,
    paddingVertical: 4,
  },
  unreadDot: {
    width: 6,
    height: 6,
    borderRadius: 3,
  },
  filterButton: {
    flexDirection: 'row',
    alignItems: 'center',
    minHeight: 44,
    gap: 4,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 12,
    paddingHorizontal: 8,
    paddingVertical: 4,
  },
  chips: {
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 16,
    paddingVertical: 10,
  },
  reconnect: {
    fontSize: 11.5,
    paddingHorizontal: 16,
    paddingBottom: 8,
  },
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
  moreRow: {
    minHeight: 36,
    justifyContent: 'center',
    paddingRight: 16,
    paddingVertical: 6,
  },
  moreLabel: {
    fontSize: 12,
  },
  banner: {
    marginHorizontal: 16,
    marginTop: 10,
    paddingHorizontal: 12,
    paddingVertical: 8,
    borderRadius: 8,
    fontSize: 12,
    overflow: 'hidden',
  },
  empty: {
    alignItems: 'center',
    marginTop: 48,
    gap: 14,
    paddingHorizontal: 32,
  },
  emptyText: {
    fontSize: 13,
    textAlign: 'center',
  },
  more: {
    fontSize: 11,
    textAlign: 'center',
    paddingTop: 18,
  },
  retry: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 8,
    paddingHorizontal: 16,
    paddingVertical: 7,
  },
  sheetLabel: {
    fontSize: 11,
    fontWeight: '600',
    paddingHorizontal: 18,
    paddingTop: 12,
    paddingBottom: 2,
  },
  sheetDone: {
    marginHorizontal: 16,
    marginTop: 10,
    borderRadius: 10,
    paddingVertical: 12,
    alignItems: 'center',
  },
  fab: {
    position: 'absolute',
    right: 20,
    width: 52,
    height: 52,
    borderRadius: 26,
    alignItems: 'center',
    justifyContent: 'center',
    shadowColor: '#000',
    shadowOpacity: 0.18,
    shadowRadius: 12,
    shadowOffset: { width: 0, height: 4 },
    elevation: 6,
  },
})
