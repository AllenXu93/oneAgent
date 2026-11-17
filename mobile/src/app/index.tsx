import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ActivityIndicator,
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
  ChevronRight,
  Folder,
  FolderOpen,
  Layers,
  Plus,
  Search,
  Settings,
  SlidersHorizontal,
} from 'lucide-react-native'

import { MenuRow, Sheet, SheetSection } from '@/components/Sheet'
import { Segmented } from '@/components/Segmented'
import { SessionRow } from '@/components/SessionRow'
import {
  ApiError,
  api,
  errorMessage,
  type Session,
  type WorkspaceGroup,
} from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { readFollows, writeFollows } from '@/lib/follows'
import {
  isLive,
  title,
  windowCutoff,
  windowLabel,
  windows,
  type Window,
} from '@/lib/format'
import { applySessions, useGatewayStream } from '@/lib/stream'
import {
  activityRows,
  directoryRows,
  open as isOpen,
  toggle,
  workspaceRows,
  type ListRow,
  type MyMode,
} from '@/lib/tree'
import { radius, useTheme } from '@/lib/theme'

// The phone follows the desktop's views: 关注 is the activity window plus
// followed rows, 目录 nests sessions under their working directory, and
// 工作空间 groups them by the server workspace that spans machines. Every
// branch opens and closes, as in the desktop sidebar.
export default function SessionListScreen() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { token, gateway, signOut } = useAuth()

  const [sessions, setSessions] = useState<Session[]>([])
  const [groups, setGroups] = useState<WorkspaceGroup[]>([])
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState('')
  const [query, setQuery] = useState('')
  const [machine, setMachine] = useState('all')
  const [engine, setEngine] = useState('all')
  const [mode, setMode] = useState<MyMode>('follow')
  const [windowChoice, setWindowChoice] = useState<Window>('1d')
  const [activeOnly, setActiveOnly] = useState(false)
  const [filterOpen, setFilterOpen] = useState(false)
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})
  const [followed, setFollowed] = useState<Set<string>>(() => new Set())
  // Render stays pure: the clock advances when a push lands, not mid-render.
  const [now, setNow] = useState(0)

  // A push that lands while a list request is in flight wins: the response is a
  // snapshot from an earlier moment and must not put back a row it just changed.
  const seq = useRef(0)

  const load = useCallback(
    async (mode: 'initial' | 'silent' | 'refresh') => {
      if (!token) return
      const mine = ++seq.current
      if (mode === 'initial') setLoading(true)
      if (mode === 'refresh') setRefreshing(true)
      try {
        const [data, workspaceGroups] = await Promise.all([
          api.list(gateway, token),
          // The tree still works without the server's groups; it falls back to
          // each row's own workspace ID.
          api.workspaces(gateway, token).catch(() => [] as WorkspaceGroup[]),
        ])
        if (mine !== seq.current) return
        setSessions(data.sessions)
        setGroups(workspaceGroups)
        setNow(Date.now())
        setError('')
      } catch (caught) {
        if (mine !== seq.current) return
        setError(errorMessage(caught))
        if (caught instanceof ApiError && caught.status === 401) void signOut()
      } finally {
        setLoading(false)
        setRefreshing(false)
      }
    },
    [gateway, token, signOut],
  )

  // Only the screen in front holds a socket; a session pushed on top of the
  // list must not leave a second connection waking on every upload.
  const [focused, setFocused] = useState(false)
  useFocusEffect(
    useCallback(() => {
      setFocused(true)
      return () => setFocused(false)
    }, []),
  )

  // The list is pushed rather than polled. A new connection asks for the whole
  // list once; after that the gateway sends only rows that changed. The slow
  // HTTP load only runs while the socket is down, so a blocked WebSocket still
  // leaves a usable list.
  const { connected } = useGatewayStream(gateway, token ?? '', focused, {
    onMessage: (message) => {
      if (message.type === 'sessions') {
        seq.current++
        if (message.full) {
          // A new connection sends the whole list; rows it no longer has were
          // removed while this screen was away.
          setSessions(message.upsert ?? [])
        } else {
          setSessions((current) => applySessions(current, message))
        }
        setNow(Date.now())
        setError('')
      } else if (message.type === 'error') {
        setError(message.message || '同步失败')
      }
    },
    onOpen: (send) => send({ op: 'list', limit: 200 }),
  })

  useFocusEffect(
    useCallback(() => {
      void load('initial')
      void readFollows().then(setFollowed)
      return undefined
    }, [load]),
  )

  useEffect(() => {
    if (!focused || !token || connected) return
    const tick = setInterval(() => void load('silent'), 15000)
    return () => clearInterval(tick)
  }, [focused, connected, token, load])

  // The pushes stop when nothing changes, so advance the clock that the
  // relative times and the activity window read. This touches no network.
  useEffect(() => {
    if (!focused) return
    const tick = setInterval(() => setNow(Date.now()), 60000)
    return () => clearInterval(tick)
  }, [focused])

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

  const machines = useMemo(
    () => Array.from(new Set(sessions.map((session) => session.machine))).sort(),
    [sessions],
  )

  const engines = useMemo(
    () => Array.from(new Set(sessions.map((session) => session.engine).filter(Boolean))).sort(),
    [sessions],
  )

  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase()
    const cutoff = now ? windowCutoff(windowChoice, now) : 0
    return sessions.filter((session) => {
      if (machine !== 'all' && session.machine !== machine) return false
      if (engine !== 'all' && session.engine !== engine) return false
      if (mode === 'follow') {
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
      if (!needle) return true
      return (
        title(session).toLowerCase().includes(needle) ||
        (session.cwd ?? '').toLowerCase().includes(needle) ||
        (session.title ?? '').toLowerCase().includes(needle) ||
        (session.workspace ?? '').toLowerCase().includes(needle) ||
        (session.model ?? '').toLowerCase().includes(needle) ||
        (session.status ?? '').toLowerCase().includes(needle)
      )
    })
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
    sessionKey,
  ])

  const rows = useMemo<ListRow[]>(() => {
    switch (mode) {
      case 'workspace':
        return workspaceRows(groups, filtered, expanded)
      case 'directory':
        return directoryRows(filtered, expanded)
      default:
        return activityRows(filtered, groups, expanded)
    }
  }, [mode, groups, filtered, expanded])

  if (!token) return <Redirect href="/settings" />

  const open = (session: Session) =>
    router.push({
      pathname: '/session',
      params: {
        machine: session.machine,
        engine: session.engine,
        native_id: session.native_id,
        title: title(session),
      },
    })

  const filtering =
    query.trim() !== '' ||
    machine !== 'all' ||
    engine !== 'all' ||
    (mode !== 'follow' && activeOnly)

  return (
    <View style={[styles.screen, { backgroundColor: c.sidebar }]}>
      <View style={{ paddingTop: insets.top }}>
        <View style={styles.brandRow}>
          <View style={{ flex: 1 }}>
            <Text style={[styles.brand, { color: c.text }]}>oneAgent</Text>
            <Text style={[styles.brandSub, { color: c.muted }]}>手机遥控器</Text>
          </View>
          <Pressable
            onPress={() => router.push('/settings')}
            hitSlop={10}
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
            placeholder="搜索标题、目录或工作空间"
            placeholderTextColor={c.muted}
            autoCapitalize="none"
            autoCorrect={false}
            clearButtonMode="while-editing"
            style={[styles.searchInput, { color: c.text }]}
          />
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
            <Text style={[styles.count, { color: c.muted }]}>
              {filtered.length} / {sessions.length}
            </Text>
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
              <Text style={{ color: c.muted, fontSize: 11 }}>{windowLabel(windowChoice)}</Text>
            </Pressable>
          </View>
        </View>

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
      </View>

      <FlatList
        data={rows}
        keyExtractor={(item) => item.key}
        renderItem={({ item }) =>
          item.kind === 'dir' ? (
            <BranchRow
              row={item}
              open={isOpen(expanded, item.key)}
              onPress={() => setExpanded((current) => toggle(current, item.key))}
            />
          ) : item.session ? (
            <SessionRow
              session={item.session}
              depth={item.depth}
              followed={followed.has(sessionKey(item.session))}
              onFollow={() => toggleFollow(item.session!)}
              onPress={() => open(item.session!)}
            />
          ) : null
        }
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
              {filtering
                ? '没有匹配的会话'
                : mode === 'follow'
                  ? `${windowLabel(windowChoice)}内没有会话，关注一个会话可以常驻这里`
                  : mode === 'workspace'
                    ? '还没有工作空间会话'
                    : '还没有会话'}
            </Text>
          )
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
              label="只看活跃"
              detail="运行中，或停下来等待回答"
              selected={activeOnly}
              onPress={() => setActiveOnly((value) => !value)}
            />
          </SheetSection>
        </ScrollView>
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
      accessibilityRole="button"
      accessibilityState={{ expanded: open }}
      style={({ pressed }) => [
        styles.branch,
        {
          paddingLeft: 16 + row.depth * 14,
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
      {row.workspace ? (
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
      style={{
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
  brandRow: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    paddingHorizontal: 16,
    paddingTop: 8,
  },
  brand: {
    fontSize: 26,
    lineHeight: 32,
    fontWeight: '700',
    letterSpacing: -0.4,
  },
  brandSub: {
    fontSize: 12,
    marginTop: 1,
  },
  iconButton: {
    width: 34,
    height: 34,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
    marginTop: 2,
  },
  search: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    marginHorizontal: 16,
    marginTop: 12,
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
    alignItems: 'center',
    paddingHorizontal: 16,
    marginTop: 12,
  },
  tabsTail: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'flex-end',
    gap: 6,
  },
  count: {
    fontSize: 11,
  },
  filterButton: {
    flexDirection: 'row',
    alignItems: 'center',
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
  branch: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    minHeight: 40,
    paddingRight: 16,
    paddingVertical: 7,
  },
  branchName: {
    flex: 1,
    fontSize: 13,
    fontWeight: '500',
  },
  branchCount: {
    fontSize: 11,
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
