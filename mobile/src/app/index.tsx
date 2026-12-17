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
  Clock3,
  Folder,
  FolderOpen,
  Layers,
  Monitor,
  Pin,
  Plus,
  Search,
  Settings,
  SlidersHorizontal,
  Star,
} from 'lucide-react-native'

import { MenuRow, Sheet, SheetSection } from '@/components/Sheet'
import { SessionRow } from '@/components/SessionRow'
import { SwipeRow } from '@/components/SwipeRow'
import { ApiError, api, errorMessage, refOf, type Session, type SessionFlags } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { hapticLight } from '@/lib/haptics'
import { legacyFollows, readFollows, writeFollows } from '@/lib/follows'
import {
  listStatusMatches,
  listStatuses,
  title,
  windowCutoff,
  windows,
  type ListStatus,
  type Window,
} from '@/lib/format'
import { useGatewayFeed } from '@/lib/gatewayStream'
import { useSessionSearch } from '@/lib/sessionSearch'
import {
  initializeRead,
  loadRead,
  unreadConversations,
  unreadSessions,
  type ReadState,
} from '@/lib/unread'
import {
  matchesSession,
  recentRows,
  resolveWorkspaces,
  sessionWorkspaceName,
  toggle,
  withAncestors,
  workspaceIndex,
  workspaceRows,
  type ListRow,
  type MyMode,
} from '@/lib/tree'
import { applyTitles, loadTitles } from '@/lib/titles'
import { radius, useTheme } from '@/lib/theme'

const noSessions: Session[] = []

type ListMenu = 'machine' | 'view' | 'filter' | null
type FilterGroup = 'workspace' | 'agent' | 'status' | 'time' | 'display'

const filterGroups: { id: FilterGroup; label: string }[] = [
  { id: 'workspace', label: '工作空间' },
  { id: 'agent', label: 'Agent' },
  { id: 'status', label: '状态' },
  { id: 'time', label: '最近更新时间' },
  { id: 'display', label: '显示' },
]

function toggleChoice<T extends string>(current: T[], value: T): T[] {
  return current.includes(value) ? current.filter(item => item !== value) : [...current, value]
}

export default function SessionListScreen() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { gateway, token, signOut } = useAuth()

  const { list, groups, error: feedError, refresh, connected, scope } = useGatewayFeed()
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
  const [engineChoices, setEngineChoices] = useState<string[]>([])
  const [workspaceChoices, setWorkspaceChoices] = useState<string[]>([])
  const [statusChoices, setStatusChoices] = useState<ListStatus[]>([])
  const [mode, setMode] = useState<MyMode>('recent')
  const [windowChoice, setWindowChoice] = useState<Window>('all')
  const [followedOnly, setFollowedOnly] = useState(false)
  const [menu, setMenu] = useState<ListMenu>(null)
  const [filterGroup, setFilterGroup] = useState<FilterGroup>('workspace')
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
  const searchText = query.trim()
  const search = useSessionSearch(gateway, token, scope, {
    q: searchText, machine: machine === 'all' ? undefined : machine,
    engine: engineChoices.length === 1 ? engineChoices[0] : undefined,
  })
  const retrySearch = search.retry

  const searchable = useMemo(() => {
    if (!search.page) return sessions
    const byKey = new Map(applyTitles(search.page.sessions, titles).map(row => [refOf(row), row]))
    for (const row of sessions) {
      const key = refOf(row)
      const found = byKey.get(key)
      if (found
        ? Date.parse(row.updated_at) >= Date.parse(found.updated_at)
        : matchesSession(row, searchText)) byKey.set(key, row)
    }
    return Array.from(byKey.values())
  }, [search.page, searchText, sessions, titles])

  const load = useCallback(async (mode: 'initial' | 'refresh') => {
    setError('')
    if (mode === 'refresh') setRefreshing(true)
    if (searchText) retrySearch()
    try {
      await refresh()
    } finally {
      setRefreshing(false)
    }
  }, [refresh, searchText, retrySearch])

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

  // Aging out of a native session's activity window may not send a push.
  useEffect(() => {
    if (!focused) return
    const tick = setInterval(() => {
      setNow(Date.now())
    }, 60_000)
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

  // A legacy follow predates explicit edits on other devices. A confirmed
  // removal also retires the old entry, so it cannot return after a restart.
  useEffect(() => {
    if (!token || !followed.size || !sessions.length) return
    const { remaining, changes } = legacyFollows(sessions, followed)
    if (remaining.size !== followed.size) {
      void writeFollows(remaining).then(() => setFollowed(remaining)).catch(() => {})
    }
    if (Object.keys(changes).length) {
      void api.setSessionFlags(gateway, token, changes).catch(() => {})
    }
  }, [gateway, token, sessions, followed])

  const toggleFlag = useCallback(
    async (session: Session, field: keyof SessionFlags) => {
      if (!token) return
      const key = refOf(session)
      const current = session[field]
      const value = !(current?.value ?? (field === 'follow' && followed.has(key)))
      const at = Math.max(Date.now(), (current?.at ?? 0) + 1)
      try {
        await api.setSessionFlags(gateway, token, { [key]: { [field]: { value, at } } })
        setError('')
        if (searchText) retrySearch()
        await refresh()
      } catch (caught) {
        if (caught instanceof ApiError && caught.status === 401) void signOut()
        setError(errorMessage(caught))
      }
    },
    [gateway, token, followed, signOut, refresh, searchText, retrySearch],
  )
  const toggleFollow = useCallback((session: Session) => void toggleFlag(session, 'follow'), [toggleFlag])

  // Archiving is a command to the machine that owns the session. The feed
  // owns the list, so re-read it once the machine has taken the row.
  const archive = useCallback(
    async (session: Session) => {
      if (!token) return
      try {
        await api.archive(gateway, token, session, true)
        setError('')
        if (searchText) retrySearch()
        await refresh()
      } catch (caught) {
        if (caught instanceof ApiError && caught.status === 401) void signOut()
        setError(errorMessage(caught))
      }
    },
    [gateway, token, signOut, refresh, searchText, retrySearch],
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
    () => Array.from(new Set([...sessions.map(session => session.engine).filter(Boolean), ...engineChoices])).sort(),
    [sessions, engineChoices],
  )
  const workspaces = useMemo(() => workspaceIndex(groups), [groups])
  const workspaceNames = useMemo(() => {
    const names = new Set(workspaceChoices)
    for (const group of groups) {
      if (machine === 'all' || group.members?.some(member => member.machine === machine)) names.add(group.name || group.id)
    }
    for (const session of sessions) {
      if (machine !== 'all' && session.machine !== machine) continue
      const name = sessionWorkspaceName(session, workspaces)
      if (name) names.add(name)
      if (session.workspace && session.workspace_override !== 'none') names.add(session.workspace)
    }
    return [...names].sort()
  }, [groups, machine, sessions, workspaceChoices, workspaces])
  const filterCount = workspaceChoices.length + engineChoices.length + statusChoices.length +
    Number(windowChoice !== 'all') + Number(followedOnly) + Number(unreadOnly)

  const unread = useMemo(() => unreadSessions(sessions, read), [sessions, read])
  const resultUnread = useMemo(
    () => search.page ? unreadSessions(searchable, read) : unread,
    [search.page, searchable, read, unread],
  )
  const unreadCount = useMemo(
    () => unreadConversations(sessions, unread),
    [sessions, unread],
  )

  const selection = useMemo(() => {
    const cutoff = windowCutoff(windowChoice, now)
    const candidates = workspaceChoices.length ? resolveWorkspaces(searchable, groups) : searchable
    const eligible = candidates.filter(session => {
      if (machine !== 'all' && session.machine !== machine) return false
      if (engineChoices.length && !engineChoices.includes(session.engine)) return false
      return !workspaceChoices.length || workspaceChoices.includes(sessionWorkspaceName(session, workspaces)) ||
        (session.workspace_override !== 'none' && workspaceChoices.includes(session.workspace ?? ''))
    })
    const direct = eligible.filter(session => {
      const key = sessionKey(session)
      if (followedOnly && !(session.follow?.value ?? followed.has(key))) return false
      if (unreadOnly && !resultUnread.has(key)) return false
      if (cutoff && !session.pin?.value && Date.parse(session.updated_at.replace(/(\.\d{3})\d+/, '$1')) < cutoff) return false
      if (statusChoices.length && !statusChoices.some(status => listStatusMatches(session, status, now))) return false
      return !!search.page || matchesSession(session, searchText)
    })
    return {
      rows: withAncestors(direct, search.page ? [...sessions, ...eligible] : eligible),
      matches: new Set(direct.map(sessionKey)),
    }
  }, [searchable, sessions, search.page, searchText, machine, engineChoices, workspaceChoices, groups,
    workspaces, windowChoice, statusChoices, now, followed, followedOnly, unreadOnly, resultUnread, sessionKey])

  const filtered = selection.rows
  const reveal = searchText || filterCount ? selection.matches : undefined
  const rows = useMemo<ListRow[]>(() => {
    if (searchText) return recentRows(filtered, expanded, now, reveal, true)
    if (mode === 'workspace') return workspaceRows(groups, filtered, expanded, reveal, showAll)
    return recentRows(filtered, expanded, now, reveal, false, showAll['timeline:older'])
  }, [mode, groups, filtered, expanded, reveal, showAll, searchText, now])

  function resetFilters() {
    setEngineChoices([])
    setWorkspaceChoices([])
    setStatusChoices([])
    setWindowChoice('all')
    setFollowedOnly(false)
    setUnreadOnly(false)
  }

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

  const filtering = !!searchText || machine !== 'all' || filterCount > 0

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
              maxLength={128}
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
          <HeaderControl icon={Monitor} label={machine === 'all' ? '全部机器' : `机器 · ${machine}`}
            active={machine !== 'all'} onPress={() => setMenu('machine')} />
          <HeaderControl icon={mode === 'recent' ? Clock3 : Layers}
            label={mode === 'recent' ? '视图 · 活跃时间' : '视图 · 工作空间'} onPress={() => setMenu('view')} />
          <HeaderControl icon={SlidersHorizontal} label="筛选" count={filterCount} active={filterCount > 0}
            onPress={() => { setFilterGroup('workspace'); setMenu('filter') }} />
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
          </View>
        </View>

        {reconnecting && !connected ? (
          <Text style={[styles.reconnect, { color: c.muted }]}>实时连接重连中…</Text>
        ) : null}
      </View>

      <FlatList
        data={rows}
        keyExtractor={(item) => item.key}
        renderItem={({ item }) => {
          if (item.kind === 'section') {
            return <Text accessibilityRole="header" style={[styles.listSection, { color: c.muted }]}>{item.name}</Text>
          }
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
          const isFollowed = session.follow?.value ?? followed.has(key)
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
                  key: 'pin',
                  label: session.pin?.value ? '取消置顶' : '置顶',
                  icon: <Pin size={17} color={c.sidebar} strokeWidth={1.8} />,
                  background: c.accent,
                  foreground: c.sidebar,
                  onPress: () => void toggleFlag(session, 'pin'),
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
                unread={unread.has(key) || resultUnread.has(key)}
                followed={isFollowed}
                onFollow={toggleFollow}
                onToggle={toggleAgents}
                onPress={open}
              />
            </SwipeRow>
          )
        }}
        ListHeaderComponent={
          (search.error || error) && rows.length > 0 ? (
            <Text style={[styles.banner, { color: c.danger, backgroundColor: c.canvas }]}>
              {search.error || error}
            </Text>
          ) : undefined
        }
        ListEmptyComponent={
          loading || search.loading ? (
            <ActivityIndicator style={{ marginTop: 48 }} color={c.muted} />
          ) : search.error ? (
            <View style={styles.empty}>
              <Text style={[styles.emptyText, { color: c.danger }]}>{search.error}</Text>
              <Pressable onPress={retrySearch} style={[styles.retry, { borderColor: c.border }]}>
                <Text style={{ color: c.text, fontSize: 13 }}>重试</Text>
              </Pressable>
            </View>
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
                : mode === 'workspace'
                  ? '还没有工作空间会话'
                  : '还没有会话'}
            </Text>
          )
        }
        ListFooterComponent={
          search.page?.next_cursor ? (
            <Pressable accessibilityRole="button" disabled={search.loading} onPress={() => void search.more()}>
              <Text style={[styles.more, { color: c.accent }]}>{search.loading ? '正在搜索…' : '加载更多结果'}</Text>
            </Pressable>
          ) : !searchText && total > sessions.length ? (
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

      <Sheet visible={menu === 'machine'} onClose={() => setMenu(null)} title="机器">
        <ScrollView style={{ maxHeight: 360 }}>
          <SheetSection>
            {['all', ...machines].map(name => <MenuRow key={name} label={name === 'all' ? '全部机器' : name}
              selected={machine === name} onPress={() => {
                if (machine !== name) setWorkspaceChoices([])
                setMachine(name)
                setMenu(null)
              }} />)}
          </SheetSection>
        </ScrollView>
      </Sheet>
      <Sheet visible={menu === 'view'} onClose={() => setMenu(null)} title="视图">
        <SheetSection>
          <MenuRow label="活跃时间" selected={mode === 'recent'} onPress={() => { setMode('recent'); setMenu(null) }} />
          <MenuRow label="工作空间" selected={mode === 'workspace'} onPress={() => { setMode('workspace'); setMenu(null) }} />
        </SheetSection>
      </Sheet>
      <Sheet visible={menu === 'filter'} onClose={() => setMenu(null)} title="筛选">
        <View style={styles.filterColumns}>
          <View style={[styles.filterCategories, { borderRightColor: c.border }]}>
            {filterGroups.map(group => <MenuRow key={group.id} label={group.label} selected={filterGroup === group.id}
              onPress={() => setFilterGroup(group.id)} />)}
            <Pressable onPress={resetFilters} disabled={!filterCount}
              accessibilityRole="button" accessibilityState={{ disabled: !filterCount }}
              style={({ pressed }) => [styles.filterReset, { borderTopColor: c.border, backgroundColor: pressed ? c.hover : 'transparent' }]}>
              <Text style={{ color: filterCount ? c.text : c.muted }}>重置</Text>
            </Pressable>
          </View>
          <ScrollView key={filterGroup} style={styles.filterOptions} keyboardShouldPersistTaps="handled">
            <SheetSection>
              {filterGroup === 'workspace' && <>
                <MenuRow label="全部工作空间" selected={!workspaceChoices.length} onPress={() => setWorkspaceChoices([])} />
                {workspaceNames.map(name => <MenuRow key={name} label={name} selected={workspaceChoices.includes(name)}
                  onPress={() => setWorkspaceChoices(current => toggleChoice(current, name))} />)}
              </>}
              {filterGroup === 'agent' && <>
                <MenuRow label="全部 Agent" selected={!engineChoices.length} onPress={() => setEngineChoices([])} />
                {engines.map(name => <MenuRow key={name} label={name} selected={engineChoices.includes(name)}
                  onPress={() => setEngineChoices(current => toggleChoice(current, name))} />)}
              </>}
              {filterGroup === 'status' && <>
                <MenuRow label="全部状态" selected={!statusChoices.length} onPress={() => setStatusChoices([])} />
                {listStatuses.map(status => <MenuRow key={status} label={status} selected={statusChoices.includes(status)}
                  onPress={() => setStatusChoices(current => toggleChoice(current, status))} />)}
              </>}
              {filterGroup === 'time' && windows.map(item => <MenuRow key={item.value} label={item.label}
                selected={windowChoice === item.value} onPress={() => setWindowChoice(item.value)} />)}
              {filterGroup === 'display' && <>
                <MenuRow label="仅关注" selected={followedOnly} toggle onPress={() => setFollowedOnly(value => !value)} />
                <MenuRow label="只看未读" selected={unreadOnly} toggle onPress={() => setUnreadOnly(value => !value)} />
              </>}
            </SheetSection>
          </ScrollView>
        </View>
        <View style={[styles.filterFooter, { borderTopColor: c.border }]}>
          <Pressable onPress={() => setMenu(null)} accessibilityRole="button" style={styles.filterAction}>
            <Text style={{ color: c.accent, fontWeight: '600' }}>完成</Text>
          </Pressable>
        </View>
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

function HeaderControl({ icon: Icon, label, active = false, count = 0, onPress }: {
  icon: typeof Monitor
  label: string
  active?: boolean
  count?: number
  onPress: () => void
}) {
  const { c } = useTheme()
  return (
    <Pressable onPress={onPress} accessibilityRole="button" accessibilityLabel={label}
      style={({ pressed }) => [styles.filterButton, { borderColor: c.border, backgroundColor: active || pressed ? c.hover : 'transparent' }]}>
      <Icon size={15} color={active ? c.text : c.muted} strokeWidth={1.8} />
      {count > 0 && <Text style={{ color: c.text, fontSize: 11 }}>{count}</Text>}
    </Pressable>
  )
}

const styles = StyleSheet.create({
  filterColumns: { flexDirection: 'row', minHeight: 210, maxHeight: 340 },
  filterCategories: { width: 116, borderRightWidth: StyleSheet.hairlineWidth, paddingRight: 4 },
  filterReset: { borderTopWidth: StyleSheet.hairlineWidth, paddingHorizontal: 10, paddingVertical: 7 },
  filterOptions: { flex: 1, paddingLeft: 4 },
  filterFooter: { flexDirection: 'row', justifyContent: 'flex-end', gap: 12, borderTopWidth: StyleSheet.hairlineWidth },
  filterAction: { paddingHorizontal: 12, paddingVertical: 10 },
  listSection: { fontSize: 11, fontWeight: '600', marginTop: 14, marginBottom: 4, marginHorizontal: 16 },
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
    justifyContent: 'center',
    minWidth: 44,
    minHeight: 44,
    gap: 4,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 12,
    paddingHorizontal: 8,
    paddingVertical: 4,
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
