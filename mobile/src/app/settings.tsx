import { useEffect, useMemo, useState, type ReactNode } from 'react'
import {
  ActivityIndicator,
  Alert,
  Linking,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  View,
} from 'react-native'
import Constants from 'expo-constants'
import { router } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { Bell, ChartNoAxesColumn, ChevronRight, Info, LogOut, Monitor, Palette, Timer, X } from 'lucide-react-native'

import { supportsSystem, useNotificationSettings } from '@/components/CompletionNotifications'
import { MenuRow, Sheet, SheetSection } from '@/components/Sheet'
import {
  ApiError,
  api,
  errorMessage,
  type MachineCLI,
  type MachineInfo,
  type MachineStatus,
  type Session,
  type UsageRow,
} from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { deleteCache, readCache, writeCache } from '@/lib/cache'
import { useGatewayFeed } from '@/lib/gatewayStream'
import { GatewayForm, GatewayLogin } from '@/components/GatewayLogin'
import { cacheHit, money, relative, shortPath, tokenCount, workspaceKey } from '@/lib/format'
import { useTheme, type Display } from '@/lib/theme'
import { workspaceIndex } from '@/lib/tree'

type EditMode = 'gateway' | 'token' | null

export default function SettingsScreen() {
  const { signedIn } = useAuth()
  return signedIn ? <SignedInSettings /> : <GatewayLogin />
}

function SignedInSettings() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { token, gateway, signOut, deviceNotice } = useAuth()

  const version = Constants.expoConfig?.version ?? '0.1.0'

  return (
    <View style={{ flex: 1, backgroundColor: c.sidebar, paddingLeft: insets.left, paddingRight: insets.right }}>
      <View
        style={{
          paddingTop: insets.top,
          backgroundColor: c.sidebar,
          flexDirection: 'row',
          alignItems: 'center',
          paddingHorizontal: 8,
          paddingBottom: 8,
        }}
      >
        {router.canGoBack() ? (
          <Pressable
            onPress={() => router.back()}
            style={styles.iconButton}
            accessibilityRole="button"
            accessibilityLabel="关闭"
          >
            <X size={21} color={c.text} strokeWidth={1.8} />
          </Pressable>
        ) : (
          <View style={styles.iconButton} />
        )}
        <Text accessibilityRole="header" style={[styles.headerTitle, { color: c.text }]}>设置</Text>
        <View style={styles.iconButton} />
      </View>

      {!!deviceNotice && <Text style={{ color: c.warning, paddingHorizontal: 16 }}>{deviceNotice}</Text>}
      <SignedIn
        gateway={gateway}
        token={token}
        version={version}
        onLeave={() => void signOut()}
      />
    </View>
  )
}

async function testNotification(test: () => Promise<string>) {
  try {
    Alert.alert('通知测试', await test())
  } catch (caught) {
    Alert.alert('通知测试失败', errorMessage(caught))
  }
}

type SettingsGroup = 'connection' | 'usage' | 'notifications' | 'appearance' | 'automation' | 'about'

// The top level is an index, not the settings themselves. Each group opens a
// second-level sheet, so the page stays short however many machines report in.
const themes = { system: '跟随系统', light: '浅色', dark: '深色' }
const settingsGroups: { id: SettingsGroup; title: string; icon: typeof Bell }[] = [
  { id: 'connection', title: '连接与机器', icon: Monitor },
  { id: 'usage', title: '用量与价格', icon: ChartNoAxesColumn },
  { id: 'notifications', title: '通知', icon: Bell },
  { id: 'appearance', title: '外观', icon: Palette },
  { id: 'automation', title: '自动化', icon: Timer },
  { id: 'about', title: '关于', icon: Info },
]

function SignedIn({
  gateway,
  token,
  version,
  onLeave,
}: {
  gateway: string
  token: string
  version: string
  onLeave: () => void
}) {
  const { c, display } = useTheme()
  const insets = useSafeAreaInsets()
  const { scope, connected, error, list } = useGatewayFeed()
  const notifications = useNotificationSettings()
  const [editing, setEditing] = useState<EditMode>(null)
  const [group, setGroup] = useState<SettingsGroup | null>(null)
  let connectionStatus = '正在建立实时连接'
  if (!scope) connectionStatus = '正在更新连接'
  else if (connected) connectionStatus = error ? '实时已连接 · 同步失败' : '实时已连接'
  else if (error) connectionStatus = list ? '网关暂不可用 · 显示缓存' : '网关暂不可用'
  const details: Record<SettingsGroup, string> = {
    connection: '网关、令牌、设备与工作空间',
    usage: '近 7 天花费与 token',
    notifications: notifications.prefs.enabled ? notifications.status : '已关闭',
    appearance: [themes[display.theme], display.density === 'compact' ? '紧凑列表' : '舒适列表', display.size + ' 号字'].join(' · '),
    automation: '定时任务',
    about: `版本 ${version}`,
  }
  return (
    <>
      <ScrollView contentContainerStyle={{ padding: 16, gap: 18, paddingBottom: insets.bottom + 24 }}>
        <View
          style={[
            styles.card,
            styles.connectionCard,
            { backgroundColor: c.canvas, borderColor: c.border },
          ]}
        >
          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 9 }}>
            <View style={{ width: 9, height: 9, borderRadius: 5, backgroundColor: error ? c.danger : connected ? c.success : c.warning }} />
            <Text accessibilityLiveRegion="polite" style={[styles.connectionTitle, { color: c.text }]}>{connectionStatus}</Text>
          </View>
          <Text selectable style={[styles.hintText, { color: c.muted }]}>{gateway}</Text>
        </View>

        <View style={[styles.card, { backgroundColor: c.canvas, borderColor: c.border, padding: 5 }]}>
          {settingsGroups.map(({ id, title, icon: Icon }, i) => (
            <View key={id}>
              {i > 0 ? <View style={{ height: StyleSheet.hairlineWidth, marginLeft: 48, backgroundColor: c.border }} /> : null}
              <MenuRow label={title} detail={details[id]} icon={<Icon size={20} color={c.accent} strokeWidth={1.8} />}
                onPress={() => setGroup(id)} />
            </View>
          ))}
        </View>

        <Pressable
          onPress={onLeave}
          accessibilityRole="button"
          style={({ pressed }) => [
            styles.card,
            {
              backgroundColor: c.canvas,
              borderColor: c.border,
              flexDirection: 'row',
              alignItems: 'center',
              justifyContent: 'center',
              gap: 8,
              minHeight: 48,
              paddingHorizontal: 16,
              paddingVertical: 13,
              opacity: pressed ? 0.7 : 1,
            },
          ]}
        >
          <LogOut size={16} color={c.danger} strokeWidth={1.8} />
          <Text style={{ color: c.danger, fontSize: 15, flexShrink: 1 }}>退出登录</Text>
        </Pressable>
      </ScrollView>

      <Sheet
        visible={group !== null}
        onClose={() => editing ? setEditing(null) : setGroup(null)}
        title={editing === 'gateway' ? '更换网关' : editing === 'token' ? '更换令牌'
          : settingsGroups.find((item) => item.id === group)?.title}
      >
        {editing ? (
          <ScrollView keyboardShouldPersistTaps="handled" contentContainerStyle={{ padding: 16 }}>
            <GatewayForm key={editing} mode={editing} onConnected={() => setEditing(null)} />
          </ScrollView>
        ) : (
          <ScrollView style={{ maxHeight: 560 }} contentContainerStyle={{ paddingBottom: 12 }}>
            {group === 'connection' ? (
              <>
                <SheetSection>
                  <Row label="网关地址" value={gateway} onPress={() => setEditing('gateway')} />
                  <Row label="网关令牌" value="已保存" onPress={() => setEditing('token')} />
                </SheetSection>
                {scope ? (
                  <View style={{ paddingHorizontal: 8, paddingTop: 12 }}>
                    <FleetPanels key={scope} gateway={gateway} token={token} />
                  </View>
                ) : null}
              </>
            ) : null}

            {group === 'usage' && scope ? (
              <View style={{ paddingHorizontal: 8 }}>
                <UsagePanel key={scope} gateway={gateway} token={token} />
              </View>
            ) : null}

            {group === 'notifications' ? (
              <SheetSection>
                <Row label="系统通知" value={notifications.prefs.enabled ? notifications.status : '关闭'}
                  onPress={supportsSystem ? () => notifications.change({ ...notifications.prefs, enabled: !notifications.prefs.enabled }) : undefined} />
                <Row label="预览会话标题" value={notifications.prefs.preview ? '会话标题可见' : '只显示状态'}
                  onPress={() => notifications.change({ ...notifications.prefs, preview: !notifications.prefs.preview })} />
                <Row label="发送测试通知" value={notifications.prefs.enabled ? '验证系统权限' : '请先开启系统通知'}
                  onPress={supportsSystem && notifications.prefs.enabled ? () => void testNotification(notifications.test) : undefined} />
                {supportsSystem && notifications.status === '系统权限未开启' ? (
                  <Row label="打开系统设置" value="允许通知" onPress={() => void Linking.openSettings()} />
                ) : null}
              </SheetSection>
            ) : null}

            {group === 'appearance' ? <Appearance /> : null}

            {group === 'automation' ? (
              <SheetSection>
                <Row label="定时任务" value="" onPress={() => router.push('/workflows')} />
              </SheetSection>
            ) : null}

            {group === 'about' ? (
              <SheetSection>
                <Row label="版本" value={version} />
              </SheetSection>
            ) : null}
          </ScrollView>
        )}
      </Sheet>
    </>
  )
}

// FleetPanels reads what the gateway knows about the machines, the agents on
// each one, the workspaces the sessions span, and the token totals. It is
// read-only: workspace names and directories are managed on the desktop, where
// the machine's registry lives.
function FleetPanels({ gateway, token }: { gateway: string; token: string }) {
  const { c } = useTheme()
  const { scope, list, groups: workspaceGroups } = useGatewayFeed()
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')
  const [machines, setMachines] = useState<MachineStatus[]>([])
  const [sessions, setSessions] = useState<Session[]>([])
  const [agents, setAgents] = useState<
    { machine: string; info?: MachineInfo; error?: string }[]
  >([])

  useEffect(() => {
    let alive = true
    let liveMachines = false
    const publish = (row: { machine: string; info?: MachineInfo; error?: string }) => {
      if (!alive) return
      setAgents(current => [...current.filter(entry => entry.machine !== row.machine), row])
    }
    void readCache<MachineStatus[]>(scope, 'machines').then(async cached => {
      if (!alive || !cached || liveMachines) return
      setMachines(cached.map(machine => ({ ...machine, online: false })))
      setLoading(false)
      await Promise.all(cached.map(async ({ machine }) => {
        const info = await readCache<MachineInfo>(scope, 'catalog', machine)
        if (!liveMachines && info) publish({ machine, info })
      }))
    })
    void api.machines(gateway, token).then(machineList => {
      if (!alive) return
      liveMachines = true
      setMachines(machineList)
      setLoading(false)
      setError('')
      writeCache(scope, 'machines', machineList)
      const names = new Set(machineList.map(row => row.machine))
      setAgents(current => current.filter(entry => names.has(entry.machine)))
      for (const { machine } of machineList) {
        let fresh = false
        void readCache<MachineInfo>(scope, 'catalog', machine).then(info => {
          if (!fresh && info) publish({ machine, info })
        })
        void api.machine(gateway, token, machine).then(info => {
          fresh = true
          if (!alive) return
          publish({ machine, info })
          writeCache(scope, 'catalog', info, machine, 100)
        }).catch(caught => {
          if (!alive) return
          if (caught instanceof ApiError && (caught.status === 403 || caught.status === 404)) {
            fresh = true
            deleteCache(scope, 'catalog', machine)
            publish({ machine, error: errorMessage(caught) })
          }
        })
      }
    }).catch(caught => {
      if (alive) {
        setError(errorMessage(caught))
        setLoading(false)
      }
    })
    void api.list(gateway, token, 500).then(data => {
      if (alive) setSessions(data.sessions)
    }).catch(() => {})
    return () => { alive = false }
  }, [scope, gateway, token])

  const visibleSessions = sessions.length > 0 ? sessions : list?.sessions ?? sessions
  const workspaces = useMemo(() => {
    const index = workspaceIndex(workspaceGroups)
    const entries = new Map<
      string,
      { key: string; name: string; repo?: string; count: number; dirs: Map<string, string[]> }
    >()
    // Every server workspace is a row, even one whose machines have no session
    // yet, so the phone shows the same workspace entity as the desktop.
    for (const group of workspaceGroups) {
      entries.set(group.id, {
        key: group.id,
        name: group.name || group.id,
        repo: group.repo,
        count: 0,
        dirs: new Map(),
      })
    }
    for (const session of visibleSessions) {
      const key = workspaceKey(session)
      if (!key) continue
      const group = index.byKey.get(key)
      const id = group?.id ?? key
      const name = group?.name || session.workspace?.trim() || key
      let entry = entries.get(id)
      if (!entry) {
        entry = { key: id, name, repo: group?.repo, count: 0, dirs: new Map() }
        entries.set(id, entry)
      }
      entry.count += 1
      if (session.cwd) {
        const dirs = entry.dirs.get(session.machine) ?? []
        if (!dirs.includes(session.cwd)) dirs.push(session.cwd)
        entry.dirs.set(session.machine, dirs)
      }
    }
    for (const group of workspaceGroups) {
      const entry = entries.get(group.id)
      if (!entry) continue
      for (const member of group.members ?? []) {
        if (!member.path) continue
        const machine = member.machine || '机器'
        const dirs = entry.dirs.get(machine) ?? []
        if (!dirs.includes(member.path)) dirs.push(member.path)
        entry.dirs.set(machine, dirs)
      }
    }
    return [...entries.values()].sort((a, b) => a.name.localeCompare(b.name, 'zh-CN'))
  }, [visibleSessions, workspaceGroups])

  if (loading && machines.length === 0) {
    return <ActivityIndicator style={{ marginVertical: 24 }} color={c.muted} />
  }

  return (
    <>
      {error ? <Text style={[styles.error, { color: c.danger }]}>{error}</Text> : null}

      <Section title={`设备 · ${machines.filter((machine) => machine.online).length}/${machines.length} 在线`}>
        {machines.length === 0 ? (
          <Row label="还没有机器" value="" />
        ) : (
          machines.map((machine) => (
            <Row
              key={machine.machine}
              label={`${machine.online ? '● ' : '○ '}${machine.machine}`}
              value={`${
                visibleSessions.filter((session) => session.machine === machine.machine).length
              } 个会话 · ${relative(machine.last_seen)}`}
            />
          ))
        )}
      </Section>

      <Section title="工作空间">
        {workspaces.length === 0 ? (
          <Row label="还没有工作空间会话" value="" />
        ) : (
          workspaces.map((workspace) => (
            <View
              key={workspace.key}
              style={[styles.row, { alignItems: 'flex-start', paddingVertical: 10 }]}
            >
              <View style={{ flex: 1, gap: 3 }}>
                <Text style={{ color: c.text, fontSize: 14, fontWeight: '500' }}>
                  {workspace.name}
                </Text>
                {workspace.repo ? (
                  <Text style={{ color: c.muted, fontSize: 11 }} numberOfLines={1}>
                    {workspace.repo}
                  </Text>
                ) : null}
                {workspace.dirs.size === 0 ? (
                  <Text style={{ color: c.muted, fontSize: 11 }}>还没有会话</Text>
                ) : (
                  [...workspace.dirs.entries()].map(([machine, dirs]) => (
                    <Text
                      key={machine}
                      style={{ color: c.muted, fontSize: 11, lineHeight: 16 }}
                      numberOfLines={2}
                    >
                      {machine} · {dirs.map(shortPath).join(', ')}
                    </Text>
                  ))
                )}
              </View>
              <Text style={{ color: c.muted, fontSize: 12 }}>{workspace.count}</Text>
            </View>
          ))
        )}
      </Section>

      {agents.map(({ machine, info, error: agentError }) => (
        <Section key={machine} title={`Agent · ${machine}`}>
          {agentError ? (
            <Row label="读取失败" value={agentError} />
          ) : !info?.clis?.length ? (
            <Row label="没有上报 agent" value="" />
          ) : (
            info.clis.map((cli) => (
              <AgentRow
                key={cli.cli}
                cli={cli}
                models={(info.models?.[cli.cli]?.models ?? []).map((model) => model.id)}
              />
            ))
          )}
        </Section>
      ))}

    </>
  )
}

const usageSpans = [
  { days: 1, label: '今天' },
  { days: 7, label: '近 7 天' },
  { days: 30, label: '近 30 天' },
]

// UsagePanel is the page's first card: what the machines spent, priced by the
// gateway. It opens on the week — long enough to be a trend, short enough that
// today's work still dominates the number.
function UsagePanel({ gateway, token }: { gateway: string; token: string }) {
  const { c } = useTheme()
  const [days, setDays] = useState(7)
  const [rows, setRows] = useState<UsageRow[]>([])
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState('')

  useEffect(() => {
    let alive = true
    const from = new Date()
    from.setHours(0, 0, 0, 0)
    from.setDate(from.getDate() - days + 1)
    void api.usage(gateway, token, from).then((next) => {
      if (!alive) return
      setRows(next)
      setError('')
    }).catch((caught) => {
      if (!alive) return
      if (caught instanceof ApiError && caught.status === 401) return
      setError(errorMessage(caught))
    }).finally(() => {
      if (alive) setLoading(false)
    })
    return () => { alive = false }
  }, [gateway, token, days])

  const summary = useMemo(() => {
    const models = new Map<
      string,
      { model: string; calls: number; input: number; output: number; cacheRead: number; cacheWrite: number; cost: number }
    >()
    let calls = 0, input = 0, output = 0, cacheRead = 0, cacheWrite = 0, cost = 0
    let priced = false, partial = false
    for (const row of rows) {
      const rowCost = row.cost_usd ?? 0
      if (row.priced) priced = true
      else partial = true
      calls += row.calls ?? 0
      input += row.input ?? 0
      output += row.output ?? 0
      cacheRead += row.cache_read ?? 0
      cacheWrite += row.cache_write ?? 0
      cost += rowCost
      let model = models.get(row.model)
      if (!model) {
        model = { model: row.model, calls: 0, input: 0, output: 0, cacheRead: 0, cacheWrite: 0, cost: 0 }
        models.set(row.model, model)
      }
      model.calls += row.calls ?? 0
      model.input += row.input ?? 0
      model.output += row.output ?? 0
      model.cacheRead += row.cache_read ?? 0
      model.cacheWrite += row.cache_write ?? 0
      model.cost += rowCost
    }
    const list = [...models.values()].sort((a, b) =>
      b.cost - a.cost || (b.input + b.output) - (a.input + a.output))
    const prompt = input + cacheRead + cacheWrite
    return {
      calls, input, output, cacheRead, cacheWrite, cost, priced, partial, list,
      hit: prompt ? cacheRead / prompt : 0,
    }
  }, [rows])

  const label = usageSpans.find((span) => span.days === days)?.label ?? ''
  return (
    <Section title="用量">
      <View style={{ padding: 12, gap: 10 }}>
        <View style={{ flexDirection: 'row', gap: 6 }}>
          {usageSpans.map((span) => (
            <Pressable
              key={span.days}
              onPress={() => {
                if (span.days === days) return
                setDays(span.days)
                setLoading(true)
              }}
              style={({ pressed }) => ({
                paddingHorizontal: 10, paddingVertical: 5, borderRadius: 8,
                backgroundColor: span.days === days ? c.accent : c.sidebar,
                opacity: pressed ? 0.75 : 1,
              })}
            >
              <Text style={{ color: span.days === days ? c.accentText : c.muted, fontSize: 12 }}>
                {span.label}
              </Text>
            </Pressable>
          ))}
          {loading ? <ActivityIndicator size="small" color={c.muted} style={{ marginLeft: 4 }} /> : null}
        </View>

        {error && !rows.length ? (
          <Text style={[styles.error, { color: c.danger }]}>{error}</Text>
        ) : summary.calls === 0 && !loading ? (
          <Text style={{ color: c.muted, fontSize: 13 }}>{label}还没有用量</Text>
        ) : (
          <>
            <View style={{ flexDirection: 'row', alignItems: 'baseline', gap: 10 }}>
              <Text style={{ color: c.text, fontSize: 30, fontWeight: '700' }}>
                {summary.priced ? (summary.partial ? `~${money(summary.cost)}` : money(summary.cost)) : '—'}
              </Text>
              <Text style={{ color: c.muted, fontSize: 12 }}>
                {summary.calls} 次调用 · 缓存命中 {cacheHit(summary.hit)}
              </Text>
            </View>
            <Text style={{ color: c.muted, fontSize: 12 }}>
              输入 {tokenCount(summary.input)} · 输出 {tokenCount(summary.output)} ·
              缓存读 {tokenCount(summary.cacheRead)} · 写 {tokenCount(summary.cacheWrite)}
            </Text>
            {summary.list.length ? (
              <View style={{ gap: 7, marginTop: 2 }}>
                {summary.list.slice(0, 5).map((model) => (
                  <View key={model.model} style={{ flexDirection: 'row', alignItems: 'center', gap: 10 }}>
                    <Text style={{ color: c.text, fontSize: 12.5, flex: 1 }} numberOfLines={1}>
                      {model.model}
                    </Text>
                    <Text style={{ color: c.muted, fontSize: 11.5 }}>
                      {model.calls} 次
                    </Text>
                    <Text style={{ color: c.text, fontSize: 12, minWidth: 54, textAlign: 'right' }}>
                      {summary.priced ? money(model.cost) : tokenCount(model.input + model.output)}
                    </Text>
                  </View>
                ))}
              </View>
            ) : null}
            {!summary.priced && summary.calls > 0 ? (
              <Text style={{ color: c.muted, fontSize: 11 }}>
                网关未上报价格，显示的是 token 用量。
              </Text>
            ) : null}
          </>
        )}
      </View>
    </Section>
  )
}

function AgentRow({ cli, models }: { cli: MachineCLI; models: string[] }) {
  const { c } = useTheme()
  return (
    <View style={[styles.row, { alignItems: 'flex-start', paddingVertical: 10 }]}>
      <View style={{ flex: 1, gap: 2 }}>
        <Text style={{ color: c.text, fontSize: 14 }}>{cli.name || cli.cli}</Text>
        {cli.installed && models.length ? (
          <Text style={{ color: c.muted, fontSize: 11, lineHeight: 15 }} numberOfLines={2}>
            {models.join(' · ')}
          </Text>
        ) : null}
      </View>
      <Text style={{ color: cli.installed ? c.success : c.muted, fontSize: 12 }}>
        {cli.installed ? (cli.version ? `已安装 ${cli.version}` : '已安装') : '未安装'}
      </Text>
    </View>
  )
}

function Section({ title, children }: { title: string; children: ReactNode }) {
  const { c } = useTheme()
  return (
    <View style={{ gap: 6 }}>
      <Text style={[styles.sectionTitle, { color: c.muted }]}>{title}</Text>
      <View style={[styles.card, { backgroundColor: c.canvas, borderColor: c.border }]}>
        {children}
      </View>
    </View>
  )
}

function Row({ label, value, onPress }: { label: string; value: string; onPress?: () => void }) {
  const { c } = useTheme()
  const body = (
    <View
      style={[
        styles.row,
        { borderBottomColor: c.border },
      ]}
    >
      <View style={styles.rowText}>
        <Text style={{ color: c.text, fontSize: 15 }}>{label}</Text>
        {value ? <Text style={[styles.hintText, { color: c.muted }]}>{value}</Text> : null}
      </View>
      {onPress ? <ChevronRight size={15} color={c.muted} strokeWidth={1.7} /> : null}
    </View>
  )
  if (!onPress) return body
  return (
    <Pressable
      onPress={onPress}
      accessibilityRole="button"
      style={({ pressed }) => ({ opacity: pressed ? 0.65 : 1 })}
    >
      {body}
    </Pressable>
  )
}

function Appearance() {
  const { c, display, update, saveError } = useTheme()
  function options<K extends keyof Display>(label: string, key: K, values: [Display[K], string][]) {
    return (
      <View style={{ gap: 9 }}>
        <Text style={{ color: c.text, fontSize: 15, fontWeight: '600' }}>{label}</Text>
        <View style={{ flexDirection: 'row', gap: 5, padding: 4, borderRadius: 14, backgroundColor: c.hover }}>
          {values.map(([value, name]) => {
            const selected = display[key] === value
            return (
              <Pressable key={value} accessibilityRole="radio" accessibilityLabel={label + '，' + name}
                accessibilityState={{ checked: selected }} onPress={() => update({ [key]: value })}
                style={({ pressed }) => ({
                  flex: 1, borderRadius: 11, alignItems: 'center', justifyContent: 'center', minHeight: 44,
                  backgroundColor: selected ? c.canvas : pressed ? c.pressed : 'transparent',
                })}>
                <Text style={{ color: selected ? c.accent : c.muted, fontSize: 14, fontWeight: selected ? '600' : '400' }}>{name}</Text>
              </Pressable>
            )
          })}
        </View>
      </View>
    )
  }
  return (
    <View style={{ padding: 18, gap: 20 }}>
      {options('主题', 'theme', [['system', themes.system], ['light', themes.light], ['dark', themes.dark]])}
      {options('会话列表', 'density', [['regular', '舒适'], ['compact', '紧凑']])}
      {options('对话字号', 'size', [[15, '小'], [16, '标准'], [18, '大']])}
      <View style={{ borderRadius: 15, padding: 16, gap: 12, borderWidth: StyleSheet.hairlineWidth, borderColor: c.border }}>
        <Text style={{ color: c.muted, fontSize: 12 }}>对话预览</Text>
        <Text style={{ color: c.text, alignSelf: 'flex-end', fontSize: display.size, padding: 12, borderRadius: 14, backgroundColor: c.bubble }}>今天的进度怎么样？</Text>
        <Text style={{ color: c.text, fontSize: display.size, lineHeight: Math.round(display.size * 1.5) }}>测试已通过。接下来我会检查看板和会话列表。</Text>
      </View>
      {saveError ? <Text accessibilityLiveRegion="polite" style={{ color: c.danger }}>外观已生效，但未能保存到本机。</Text> : null}
    </View>
  )
}

const styles = StyleSheet.create({
  headerTitle: {
    flex: 1,
    textAlign: 'center',
    fontSize: 16,
    fontWeight: '600',
  },
  iconButton: {
    width: 48,
    height: 48,
    alignItems: 'center',
    justifyContent: 'center',
  },
  error: {
    fontSize: 14,
    lineHeight: 20,
    marginTop: 4,
  },
  hintText: {
    fontSize: 13,
    lineHeight: 19,
  },
  connectionCard: {
    padding: 16,
    gap: 6,
  },
  connectionTitle: {
    fontSize: 17,
    fontWeight: '600',
  },
  card: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 17,
    overflow: 'hidden',
  },
  sectionTitle: {
    fontSize: 12,
    paddingLeft: 4,
  },
  row: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    minHeight: 48,
    paddingHorizontal: 12,
    paddingVertical: 8,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
  rowText: {
    flex: 1,
    gap: 3,
  },
})
