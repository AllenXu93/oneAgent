import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  ActivityIndicator,
  Pressable,
  RefreshControl,
  ScrollView,
  SectionList,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native'
import { Redirect, router, useFocusEffect } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { Plus, Search, Settings } from 'lucide-react-native'

import { Segmented } from '@/components/Segmented'
import { SessionRow } from '@/components/SessionRow'
import { ApiError, api, errorMessage, type Session } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { readFollows, writeFollows } from '@/lib/follows'
import { isLive, title, workspaceKey } from '@/lib/format'
import { applySessions, useGatewayStream } from '@/lib/stream'
import { radius, useTheme } from '@/lib/theme'

// follow is the desktop's 关注 view: a session touched in the last day, plus
// anything still running, waiting, or followed. all is every unarchived
// session. workspace groups by the cross-machine workspace ID, not by a local
// path.
type Mode = 'follow' | 'all' | 'workspace'

export default function SessionListScreen() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { token, gateway, signOut } = useAuth()

  const [sessions, setSessions] = useState<Session[]>([])
  const [loading, setLoading] = useState(true)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState('')
  const [query, setQuery] = useState('')
  const [machine, setMachine] = useState('all')
  const [mode, setMode] = useState<Mode>('follow')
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
        const data = await api.list(gateway, token)
        if (mine !== seq.current) return
        setSessions(data.sessions)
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
  // relative times and the 24-hour window read. This touches no network.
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

  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase()
    const cutoff = now - 24 * 3_600_000
    return sessions.filter((session) => {
      if (machine !== 'all' && session.machine !== machine) return false
      if (mode === 'follow' && now && !isLive(session)) {
        const updated = Date.parse(session.updated_at)
        const recent = Number.isFinite(updated) && updated >= cutoff
        if (!recent && !followed.has(sessionKey(session))) return false
      }
      if (!needle) return true
      return (
        title(session).toLowerCase().includes(needle) ||
        (session.cwd ?? '').toLowerCase().includes(needle) ||
        (session.title ?? '').toLowerCase().includes(needle) ||
        (session.workspace ?? '').toLowerCase().includes(needle)
      )
    })
  }, [sessions, query, machine, mode, now, followed, sessionKey])

  const sections = useMemo(() => {
    const byRecent = (a: Session, b: Session) =>
      Date.parse(b.updated_at) - Date.parse(a.updated_at)
    if (mode === 'workspace') {
      const groups = new Map<string, { name: string; data: Session[] }>()
      for (const session of filtered) {
        const key = workspaceKey(session) || '__none'
        const group = groups.get(key)
        if (group) {
          group.data.push(session)
        } else {
          groups.set(key, {
            name: session.workspace?.trim() || '未归类',
            data: [session],
          })
        }
      }
      return [...groups.values()]
        .sort((a, b) => {
          if (a.name === '未归类') return 1
          if (b.name === '未归类') return -1
          return a.name.localeCompare(b.name, 'zh-CN')
        })
        .map((group) => ({
          title: group.name,
          data: group.data.sort(byRecent),
        }))
    }
    const live = filtered.filter(isLive).sort(byRecent)
    const result: { title: string; data: Session[] }[] = []
    if (live.length) result.push({ title: '运行中', data: live })
    if (mode === 'follow') {
      // A followed session is a section of its own, so it stays visible after
      // it stops being recent without pushing the recent rows aside.
      const followedRows = filtered
        .filter((session) => !isLive(session) && followed.has(sessionKey(session)))
        .sort(byRecent)
      const recent = filtered
        .filter((session) => !isLive(session) && !followed.has(sessionKey(session)))
        .sort(byRecent)
      if (followedRows.length) result.push({ title: '已关注', data: followedRows })
      if (recent.length) result.push({ title: '最近 24 小时', data: recent })
      return result
    }
    const recent = filtered.filter((session) => !isLive(session)).sort(byRecent)
    if (recent.length) result.push({ title: '最近', data: recent })
    return result
  }, [filtered, mode, followed, sessionKey])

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
              { value: 'all', label: '所有' },
              { value: 'workspace', label: '工作空间' },
            ]}
          />
          <Text style={[styles.count, { color: c.muted }]}>
            {filtered.length} / {sessions.length}
          </Text>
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

      <SectionList
        sections={sections}
        keyExtractor={(item) => `${item.machine}:${item.engine}:${item.native_id}`}
        renderItem={({ item }) => (
          <SessionRow
            session={item}
            followed={followed.has(sessionKey(item))}
            onFollow={() => toggleFollow(item)}
            onPress={() => open(item)}
          />
        )}
        renderSectionHeader={({ section }) => (
          <Text style={[styles.section, { color: c.muted }]}>
            {section.title} · {section.data.length}
          </Text>
        )}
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
              {query || machine !== 'all'
                ? '没有匹配的会话'
                : mode === 'follow'
                  ? '最近 24 小时没有会话，关注一个会话可以常驻这里'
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
        stickySectionHeadersEnabled={false}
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
    </View>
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
  count: {
    flex: 1,
    textAlign: 'right',
    fontSize: 11,
  },
  chips: {
    alignItems: 'center',
    gap: 8,
    paddingHorizontal: 16,
    paddingVertical: 10,
  },
  section: {
    fontSize: 12,
    fontWeight: '500',
    paddingHorizontal: 16,
    paddingTop: 14,
    paddingBottom: 6,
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
