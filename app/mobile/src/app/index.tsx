import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ActivityIndicator,
  Alert,
  FlatList,
  useWindowDimensions,
  Pressable,
  RefreshControl,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from 'react-native'
import { Redirect, router, useFocusEffect } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import {
  Archive,
  CircleHelp,
  Pin,
} from 'lucide-react-native'

import { MenuRow, Sheet, SheetSection } from '@/components/Sheet'
import { BranchRow, SessionRow } from '@/components/SessionRow'
import { MessageResult, SessionPreview } from '@/components/SessionPreview'
import { AssistantPanel } from '@/components/AssistantPanel'
import { BoardFilters, ListTabs, ListToolbar, SearchScope } from '@/components/SessionNavigation'
import { SessionListHeader, summaryStatuses } from '@/components/SessionListHeader'
import { SwipeRow } from '@/components/SwipeRow'
import { ApiError, api, errorMessage, refOf, type MessageHit, type Session } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { hapticLight } from '@/lib/haptics'
import { legacyFollows, mergeSessionFlags, readFollows, togglePinFlags, withPins, writeFollows } from '@/lib/follows'
import {
  listStatusMatches,
  relative,
  listStatuses,
  title,
  inActivityWindow,
  windowCutoff,
  windowLabel,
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
  boardRows,
  matchesSession,
  recentRows,
  filterWorkspaceFamilies,
  sessionKey,
  toggle,
  withAncestors,
  workspaceIndex,
  workspaceFilters,
  workspaceOf,
  workspaceRows,
  type ListRow,
  type MyMode,
} from '@/lib/tree'
import { applyTitles, loadTitles } from '@/lib/titles'
import { useTheme } from '@/lib/theme'

const noSessions: Session[] = []

type SearchRow = ListRow | { kind: 'message'; key: string; hit: MessageHit }
type ListMenu = 'machine' | 'filter' | 'boardFilter' | null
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
  // A list can stay mounted behind Settings. Never replay its query on a new connection.
  const { scope } = useGatewayFeed()
  return <SessionList key={scope} />
}

function SessionList() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { gateway, token, signOut, isCurrentConnection } = useAuth()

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
  const [columns, setColumns] = useState(true)
  const laneWidth = Math.min(370, useWindowDimensions().width - 54)
  const listRef = useRef<FlatList<SearchRow>>(null)
  const [previewKey, setPreviewKey] = useState('')
  const preview = useCallback((session: Session) => {
    if (isCurrentConnection()) setPreviewKey(refOf(session))
  }, [isCurrentConnection])
  const [searchOpen, setSearchOpen] = useState(false)
  const [messageSearch, setMessageSearch] = useState(false)
  const [query, setQuery] = useState('')
  const [machine, setMachine] = useState('all')
  const [engineChoices, setEngineChoices] = useState<string[]>([])
  const [workspaceChoices, setWorkspaceChoices] = useState<string[]>([])
  const [statusChoices, setStatusChoices] = useState<ListStatus[]>([])
  const [assistant, setAssistant] = useState(false)
  const [mode, setMode] = useState<MyMode>('recent')
  const [windowChoice, setWindowChoice] = useState<Window>('all')
  const [pinnedOnly, setPinnedOnly] = useState(false)
  const [menu, setMenu] = useState<ListMenu>(null)
  const [filterGroup, setFilterGroup] = useState<FilterGroup>('workspace')
  const [boardExpanded, setBoardExpanded] = useState<Record<string, boolean>>({})
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})
  // showAll is a branch whose sessions past the first few the user asked to see.
  const [showAll, setShowAll] = useState<Record<string, boolean>>({})
  const [followed, setFollowed] = useState<Set<string>>(() => new Set())
  // One row at a time shows its swipe actions, as in the phone's own lists.
  const [openRow, setOpenRow] = useState<string | null>(null)
  const [read, setRead] = useState<ReadState | null>(null)
  const [unreadOnly, setUnreadOnly] = useState(false)
  const [focused, setFocused] = useState(false)
  // Render stays pure: the clock advances when a push lands, not mid-render.
  const [now, setNow] = useState(() => Date.now())
  const searchText = query.trim()
  const search = useSessionSearch(gateway, token, scope, {
    q: searchText, messages: messageSearch, machine: machine === 'all' ? undefined : machine,
    engine: engineChoices.length === 1 ? engineChoices[0] : undefined,
  })
  const retrySearch = search.retry

  const searchRows = useMemo(() => {
    if (!search.page) return messageSearch ? noSessions : sessions
    const byKey = new Map(applyTitles(search.page.sessions, titles).map(row => [refOf(row), row]))
    for (const row of sessions) {
      const key = refOf(row)
      const found = byKey.get(key)
      if (messageSearch && (row.owner || row.archived)) {
        byKey.delete(key)
      } else if (found) {
        const newer = Date.parse(row.updated_at) >= Date.parse(found.updated_at)
        byKey.set(key, newer ? mergeSessionFlags(row, found) : mergeSessionFlags(found, row))
      } else if (!messageSearch && matchesSession(row, searchText)) {
        byKey.set(key, row)
      }
    }
    return Array.from(byKey.values())
  }, [search.page, searchText, sessions, titles, messageSearch])

  const searchable = useMemo(() => withPins(searchRows, followed), [searchRows, followed])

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
    if (!scope || !list) return
    const at = Date.now()
    void initializeRead(scope, list.sessions, at).then((next) => {
      if (next) setRead(current => current?.since ? current : next)
    })
  }, [list, scope])

  useFocusEffect(
    useCallback(() => {
      if (!scope) return
      let alive = true
      setFocused(true)
      setNow(Date.now())
      // Returning from a conversation brings its new read mark and any title
      // chosen there with it.
      void readFollows(scope).then(saved => { if (alive) setFollowed(saved) })
      void loadRead(scope).then(saved => { if (alive) setRead(current => saved.since ? saved : current ?? saved) })
      void loadTitles(scope).then(saved => { if (alive) setTitles(saved) })
      return () => {
        alive = false
        setPreviewKey('')
        setFocused(false)
      }
    }, [scope]),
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

  // A legacy follow predates explicit edits on other devices. A confirmed
  // removal also retires the old entry, so it cannot return after a restart.
  useEffect(() => {
    if (!scope || !token || !followed.size || !sessions.length) return
    const { remaining, changes } = legacyFollows(sessions, followed)
    if (remaining.size !== followed.size) {
      void writeFollows(scope, remaining).then(() => setFollowed(remaining)).catch(() => {})
    }
    if (Object.keys(changes).length) {
      void api.setSessionFlags(gateway, token, changes).catch(() => {})
    }
  }, [gateway, token, scope, sessions, followed])

  const togglePin = useCallback(
    async (session: Session) => {
      if (!token) return
      try {
        await api.setSessionFlags(gateway, token, { [refOf(session)]: togglePinFlags(session) })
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
        session.engine === 'agy' ? '仅在 oneAgent 中归档。AGY 原生归档请在 Agent View 按 F3。' : '同步归档本机的会话记录，可随时恢复。',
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

  const catalog = useMemo(() => search.page ? [...sessions, ...search.page.sessions] : sessions, [sessions, search.page])
  const machines = useMemo(
    () => Array.from(new Set(catalog.map(session => session.machine))).sort(),
    [catalog],
  )

  const engines = useMemo(
    () => Array.from(new Set([...catalog.map(session => session.engine).filter(Boolean), ...engineChoices])).sort(),
    [catalog, engineChoices],
  )
  const workspaces = useMemo(() => workspaceIndex(groups), [groups])
  const workspaceOptions = useMemo(
    () => workspaceFilters(catalog, groups, machine, workspaces),
    [catalog, groups, machine, workspaces],
  )
  const filterCount = workspaceChoices.length + engineChoices.length + statusChoices.length +
    Number(windowChoice !== 'all') + Number(pinnedOnly) + Number(unreadOnly)

  const unread = useMemo(() => unreadSessions(sessions, read), [sessions, read])
  const unreadTotal = useMemo(() => unreadConversations(sessions, unread), [sessions, unread])
  const resultUnread = useMemo(
    () => search.page ? unreadSessions(searchable, read) : unread,
    [search.page, searchable, read, unread],
  )
  const board = mode === 'board' && !searchText && !messageSearch
  const selection = useMemo(() => {
    const cutoff = windowCutoff(windowChoice, now)
    const candidates = filterWorkspaceFamilies(searchable, groups, workspaceChoices, search.page ? sessions : undefined)
    const eligible = candidates.filter(session =>
      (machine === 'all' || session.machine === machine) &&
      (!engineChoices.length || engineChoices.includes(session.engine)))
    const matches = eligible.filter(session => {
      const key = sessionKey(session)
      if (pinnedOnly && !session.pin?.value) return false
      if (unreadOnly && !resultUnread.has(key)) return false
      if (!inActivityWindow(session, cutoff, mode !== 'board')) return false
      return !!search.page || matchesSession(session, searchText)
    })
    const direct = statusChoices.length
      ? matches.filter(session => statusChoices.some(status => listStatusMatches(session, status, now)))
      : matches
    return {
      rows: withAncestors(direct, search.page ? [...withPins(sessions, followed), ...eligible] : eligible),
      matches: new Set(direct.map(sessionKey)),
      unreadCount: unreadConversations(direct, resultUnread),
      summary: summaryStatuses.map(status => matches.filter(session => listStatusMatches(session, status, now)).length),
    }
  }, [searchable, sessions, search.page, searchText, machine, engineChoices, workspaceChoices, groups,
    mode, windowChoice, statusChoices, now, followed, pinnedOnly, unreadOnly, resultUnread])

  useEffect(() => {
    listRef.current?.scrollToOffset({ offset: 0, animated: false })
  }, [workspaceChoices, windowChoice, searchText, messageSearch])

  const filtered = selection.rows
  const reveal = searchText || filterCount ? selection.matches : undefined
  const rows = useMemo<SearchRow[]>(() => {
    if (messageSearch) {
      const visible = new Map(filtered.map(row => [sessionKey(row), row]))
      const results: SearchRow[] = []
      for (const hit of search.page?.hits ?? []) {
        const key = sessionKey(hit.session)
        const session = visible.get(key)
        if (session && selection.matches.has(key)) {
          results.push({ kind: 'message', key: 'message:' + hit.id, hit: { ...hit, session } })
        }
      }
      return results
    }
    if (searchText) return recentRows(filtered, expanded, now, reveal, true)
    if (mode === 'board') return boardRows(filtered, boardExpanded, now, reveal)
    if (mode === 'workspace') return workspaceRows(groups, filtered, expanded, reveal, showAll)
    return recentRows(filtered, expanded, now, reveal, false, showAll['timeline:older'])
  }, [mode, groups, filtered, expanded, boardExpanded, reveal, showAll, searchText, now,
    messageSearch, search.page, selection.matches])
  const result = previewKey && messageSearch ? rows.find(item => item.key === previewKey) : undefined
  const hit = result?.kind === 'message' ? result.hit : undefined
  const selected = previewKey && board ? filtered.find(session => refOf(session) === previewKey) : hit?.session
  // Don't reopen a dismissed preview if a removed row resurfaces later.
  if (previewKey && !selected) setPreviewKey('')

  function resetFilters() {
    setEngineChoices([])
    setWorkspaceChoices([])
    setStatusChoices([])
    setWindowChoice('all')
    setPinnedOnly(false)
    setUnreadOnly(false)
  }

  function clearConditions() {
    setQuery('')
    setMachine('all')
    resetFilters()
  }

  const toggleAgents = useCallback((session: Session, isOpen: boolean) => {
    const update = board ? setBoardExpanded : setExpanded
    update(current => toggle(current, 'session:' + sessionKey(session), isOpen))
  }, [board])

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

  const dock = (
        <ListTabs mode={assistant ? 'assistant' : mode} bottom={insets.bottom} unread={unreadTotal}
          openSettings={() => router.push('/settings')}
          setMode={next => {
            setAssistant(next === 'assistant')
            if (next === 'assistant') return
            setMode(next)
            setOpenRow(null)
            listRef.current?.scrollToOffset({ offset: 0, animated: next === mode })
          }} />
  )
  if (assistant) return <AssistantPanel gateway={gateway} token={token} dock={dock} onExit={() => setAssistant(false)} />
  const quickFilter = menu === 'boardFilter'
  const workspaceLabel = workspaceChoices.length > 1 ? workspaceChoices.length + ' 个工作空间'
    : workspaceChoices.length ? workspaceOptions.find(item => item.key === workspaceChoices[0])?.name || '已选工作空间' : undefined
  const filtering = !!searchText || machine !== 'all' || filterCount > 0

  const showColumns = board && !searchOpen && columns && rows.length > 0
  const lanes: { title: SearchRow; items: SearchRow[] }[] = []
  if (showColumns) {
    for (const row of rows) {
      if (row.kind === 'section') lanes.push({ title: row, items: [] })
      else lanes.at(-1)?.items.push(row)
    }
  }
  const header = (
    <SessionListHeader
      loading={loading}
      summary={selection.summary}
      statusChoices={statusChoices}
      selectStatus={status => setStatusChoices(current => current.length === 1 && current[0] === status ? [] : [status])}
      query={query}
      pinnedOnly={pinnedOnly}
      togglePinned={() => setPinnedOnly(value => !value)}
      unreadCount={selection.unreadCount}
      unreadOnly={unreadOnly}
      toggleUnread={() => setUnreadOnly(value => !value)}
      messages={messageSearch}
      resultCount={messageSearch ? rows.length : selection.matches.size}
      searching={search.loading}
      filtering={filtering}
      clearConditions={clearConditions}
      reconnecting={reconnecting && !connected}
      error={search.error || error}
    />
  )
  function renderRow({ item }: { item: SearchRow }) {
    if (item.kind === 'message') {
      return <MessageResult hit={item.hit} onPress={() => { if (isCurrentConnection()) setPreviewKey(item.key) }} />
    }
    if (item.kind === 'section') {
      const color = !board ? c.muted : item.name === '待回答' ? c.warning :
        item.name === '运行中' ? c.running : item.name === '失败' ? c.danger : c.muted
      return (
        <View style={styles.listSection}>
          {board ? <View style={{ width: 8, height: 8, borderRadius: 4, backgroundColor: color }} /> : null}
          <Text accessibilityRole="header" style={{ color, fontWeight: '600', fontSize: board ? 15 : 13 }}>{item.name}</Text>
          <Text style={{ color: c.muted, fontSize: 12 }}>{item.count}</Text>
        </View>
      )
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
          accessibilityLabel={[item.name, item.hiddenWaiting && '有会话待回答', item.hiddenRunning && '有会话运行中'].filter(Boolean).join('，')}
          style={({ pressed }) => [
            styles.moreRow,
            {
              paddingLeft: 16 + Math.min(4, item.depth) * 14,
              backgroundColor: pressed ? c.hover : 'transparent',
            },
          ]}
        >
          <Text style={[styles.moreLabel, { color: c.muted }]}>{item.name}</Text>
          {item.hiddenWaiting ? <CircleHelp size={16} color={c.warning} /> : null}
          {item.hiddenRunning ? <ActivityIndicator size="small" color={c.running} /> : null}
        </Pressable>
      )
    }
    const session = item.session
    if (!session) return null
    const key = sessionKey(session)
    const card = (
        <SessionRow
          session={session}
          rowKey={item.key}
          updated={relative(session.updated_at)}
          onReveal={setOpenRow}
          label={item.name}
          workspaceName={workspaceOf(session, workspaces)?.name}
          hiddenRunning={item.hiddenRunning}
          hiddenWaiting={item.hiddenWaiting}
          preview={board}
          agentDepth={item.agentDepth}
          childCount={item.childCount}
          expanded={item.expanded}
          forcedOpen={item.forcedOpen}
          depth={item.depth}
          workspaceTree={mode === 'workspace' && !searchText}
          unread={unread.has(key) || resultUnread.has(key)}
          onToggle={toggleAgents}
          onPress={board ? preview : open}
        />
    )
    if (showColumns) return (
      <View style={{ margin: 6, borderWidth: StyleSheet.hairlineWidth, borderColor: c.border,
        backgroundColor: c.surface, borderRadius: 14, overflow: 'hidden' }}>
        {card}
      </View>
    )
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
            key: 'pin',
            label: session.pin?.value ? '取消置顶' : '置顶',
            icon: <Pin size={17} color={c.sidebar} strokeWidth={1.8} />,
            background: c.accent,
            foreground: c.sidebar,
            onPress: () => void togglePin(session),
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
        {card}
      </SwipeRow>
    )
  }

  return (
    <View style={[styles.screen, { backgroundColor: c.canvas, paddingLeft: insets.left, paddingRight: insets.right }]}>
      <View style={{ paddingTop: insets.top }}>
        <ListToolbar
          machine={machine}
          openMachines={() => setMenu('machine')}
          filterCount={filterCount}
          openFilters={() => { setFilterGroup('workspace'); setMenu('filter') }}
          openSearch={() => {
            setOpenRow(null)
            setSearchOpen(true)
            listRef.current?.scrollToOffset({ offset: 0, animated: false })
          }}
          searching={searchOpen}
          messages={messageSearch}
          query={query}
          setQuery={setQuery}
          closeSearch={() => { setQuery(''); setSearchOpen(false); setMessageSearch(false) }}
          create={() => router.push(machine === 'all' ? '/new' : { pathname: '/new', params: { machine } })}
        />
        {searchOpen ? <SearchScope messages={messageSearch} onChange={setMessageSearch} /> : null}
        {board && !searchOpen ? (
          <BoardFilters columns={columns} toggle={() => setColumns(value => !value)} workspace={workspaceLabel} time={windowChoice === 'all' ? undefined : '近 ' + windowLabel(windowChoice)}
            open={group => { setFilterGroup(group); setMenu('boardFilter') }} />
        ) : null}
      </View>

      {showColumns ? <>
        {header}
        <ScrollView horizontal style={{ flex: 1 }} contentContainerStyle={{ padding: 10, gap: 10 }}
          snapToInterval={laneWidth + 10} decelerationRate="fast" showsHorizontalScrollIndicator={false}>
          {lanes.map(lane => (
            <View key={lane.title.key} style={{ width: laneWidth, backgroundColor: c.sidebar, borderRadius: 18 }}>
              {renderRow({ item: lane.title })}
              <FlatList style={{ flex: 1 }} data={lane.items} keyExtractor={item => item.key} renderItem={renderRow}
                refreshing={refreshing} onRefresh={() => void load('refresh')} />
            </View>
          ))}
        </ScrollView>
      </> : <FlatList
        style={{ flex: 1 }}
        ref={listRef}
        data={rows}
        keyExtractor={(item) => item.key}
        renderItem={renderRow}
        keyboardShouldPersistTaps="handled"
        keyboardDismissMode="on-drag"
        ListHeaderComponent={header}
        ListEmptyComponent={
          messageSearch && !searchText ? (
            <View style={styles.empty}>
              <Text style={[styles.emptyTitle, { color: c.text }]}>搜索历史消息</Text>
              <Text style={[styles.emptyText, { color: c.muted }]}>输入关键词，查找你和 Agent 的消息。点开结果可预览前文。</Text>
            </View>
          ) : loading || search.loading ? (
            <ActivityIndicator style={{ marginTop: 48 }} color={c.muted} />
          ) : search.error ? (
            <View style={styles.empty}>
              <Text style={[styles.emptyText, { color: c.danger }]}>{search.error}</Text>
              <Pressable onPress={retrySearch} accessibilityRole="button" style={[styles.retry, { borderColor: c.border }]}>
                <Text style={{ color: c.text, fontSize: 13 }}>重试</Text>
              </Pressable>
            </View>
          ) : error ? (
            <View style={styles.empty}>
              <Text style={[styles.emptyText, { color: c.danger }]}>{error}</Text>
              <Pressable
                onPress={() => void load('initial')}
                accessibilityRole="button"
                style={[styles.retry, { borderColor: c.border }]}
              >
                <Text style={{ color: c.text, fontSize: 13 }}>重试</Text>
              </Pressable>
            </View>
          ) : (
            <View style={styles.empty}>
              <Text accessibilityRole="header" style={[styles.emptyTitle, { color: c.text }]}>
                {messageSearch ? (search.page?.next_cursor ? '本页没有符合筛选条件的消息' : '没有匹配的消息') : unreadOnly
                  ? '没有未读会话'
                  : filtering
                    ? '没有匹配的会话'
                    : mode === 'workspace'
                      ? '还没有工作空间会话'
                      : '还没有会话'}
              </Text>
              {filtering ? (
                <Pressable
                  onPress={clearConditions}
                  accessibilityRole="button"
                  style={({ pressed }) => [styles.retry, { borderColor: c.border, backgroundColor: pressed ? c.hover : c.canvas }]}
                >
                  <Text style={{ color: c.text, fontSize: 14 }}>清除条件</Text>
                </Pressable>
              ) : null}
            </View>
          )
        }
        ListFooterComponent={
          search.page?.next_cursor ? (
            <Pressable accessibilityRole="button" disabled={search.loading} onPress={() => void search.more()}>
              <Text style={[styles.more, { color: c.accent }]}>{search.loading ? '正在搜索…' : '加载更多结果'}</Text>
            </Pressable>
          ) : !messageSearch && !searchText && total > sessions.length ? (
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
        contentContainerStyle={{ paddingBottom: searchOpen ? insets.bottom + 20 : 12 }}
      />}

      {!searchOpen ? (
        dock
      ) : null}

      {selected && focused ? (
        <SessionPreview key={previewKey} session={selected} hit={hit} onInvalidHit={retrySearch}
          onClose={() => setPreviewKey('')}
          onOpen={() => { setPreviewKey(''); if (isCurrentConnection()) open(selected) }} />
      ) : null}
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
      <Sheet visible={menu === 'filter' || quickFilter} onClose={() => setMenu(null)}
        title={quickFilter ? (filterGroup === 'workspace' ? '工作空间' : '最近更新时间') : '筛选'}>
        <View style={quickFilter ? { flexShrink: 1 } : styles.filterColumns}>
          {!quickFilter && <ScrollView style={[styles.filterCategories, { borderRightColor: c.border }]} keyboardShouldPersistTaps="handled">
            {filterGroups.map(group => <MenuRow key={group.id} label={group.label} selected={filterGroup === group.id}
              onPress={() => setFilterGroup(group.id)} />)}
            <Pressable onPress={resetFilters} disabled={!filterCount}
              accessibilityRole="button" accessibilityState={{ disabled: !filterCount }}
              style={({ pressed }) => [styles.filterReset, { borderTopColor: c.border, backgroundColor: pressed ? c.hover : 'transparent' }]}>
              <Text style={{ color: filterCount ? c.text : c.muted }}>重置</Text>
            </Pressable>
          </ScrollView>}
          <ScrollView key={filterGroup} style={quickFilter ? { maxHeight: 400 } : styles.filterOptions} keyboardShouldPersistTaps="handled">
            <SheetSection>
              {filterGroup === 'workspace' && <>
                <MenuRow label="全部工作空间" selected={!workspaceChoices.length} onPress={() => setWorkspaceChoices([])} />
                {!workspaceOptions.length && <Text style={{ color: c.muted, padding: 12 }}>当前机器没有可选工作空间</Text>}
                {workspaceOptions.map(({ key, name, detail }) => <MenuRow key={key} label={name} detail={detail}
                  toggle selected={workspaceChoices.includes(key)}
                  onPress={() => setWorkspaceChoices(current => toggleChoice(current, key))} />)}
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
                selected={windowChoice === item.value} onPress={() => {
                  setWindowChoice(item.value)
                  if (quickFilter) setMenu(null)
                }} />)}
              {filterGroup === 'display' && <>
                <MenuRow label="仅置顶" selected={pinnedOnly} toggle onPress={() => setPinnedOnly(value => !value)} />
                <MenuRow label="只看未读" selected={unreadOnly} toggle onPress={() => setUnreadOnly(value => !value)} />
              </>}
            </SheetSection>
          </ScrollView>
        </View>
        {(!quickFilter || filterGroup === 'workspace') && <View style={[styles.filterFooter, { borderTopColor: c.border }]}>
          <Pressable onPress={() => setMenu(null)} accessibilityRole="button" style={styles.filterAction}>
            <Text style={{ color: c.accent, fontWeight: '600' }}>完成</Text>
          </Pressable>
        </View>}
      </Sheet>
    </View>
  )
}

const styles = StyleSheet.create({
  filterColumns: { flexDirection: 'row', height: 320, flexShrink: 1 },
  filterCategories: { width: 116, flexGrow: 0, flexShrink: 0, borderRightWidth: StyleSheet.hairlineWidth, paddingRight: 4 },
  filterReset: { minHeight: 44, justifyContent: 'center', borderTopWidth: StyleSheet.hairlineWidth, paddingHorizontal: 10, paddingVertical: 7 },
  filterOptions: { flex: 1, paddingLeft: 4 },
  filterFooter: { flexDirection: 'row', justifyContent: 'flex-end', gap: 12, borderTopWidth: StyleSheet.hairlineWidth },
  filterAction: { minHeight: 44, justifyContent: 'center', paddingHorizontal: 12, paddingVertical: 10 },
  screen: {
    flex: 1,
  },
  listSection: {
    flexDirection: 'row', alignItems: 'center', gap: 7,
    marginTop: 16, marginBottom: 4, marginHorizontal: 18,
  },
  moreRow: {
    minHeight: 44,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingRight: 16,
    paddingVertical: 6,
  },
  moreLabel: {
    fontSize: 12,
  },
  empty: {
    alignItems: 'center',
    marginTop: 48,
    gap: 14,
    paddingHorizontal: 32,
  },
  emptyTitle: {
    fontSize: 16,
    fontWeight: '600',
    textAlign: 'center',
  },
  emptyText: {
    fontSize: 13,
    textAlign: 'center',
  },
  more: {
    minHeight: 44,
    fontSize: 13,
    textAlign: 'center',
    paddingTop: 18,
  },
  retry: {
    minHeight: 44,
    justifyContent: 'center',
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 8,
    paddingHorizontal: 16,
    paddingVertical: 7,
  },

})
