import { useEffect, useMemo, useState, type ReactNode } from 'react'
import {
  ActivityIndicator,
  Alert,
  Linking,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native'
import Constants from 'expo-constants'
import { router } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { ChevronRight, Eye, EyeOff, LogOut, X } from 'lucide-react-native'

import { supportsSystem, useNotificationSettings } from '@/components/CompletionNotifications'
import { sendTestNotification } from '@/lib/completionDevice'
import { Sheet, SheetSection } from '@/components/Sheet'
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
import { normalizeGateway } from '@/lib/config'
import { cacheHit, money, relative, shortPath, tokenCount, workspaceKey } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { workspaceIndex } from '@/lib/tree'

type EditMode = 'gateway' | 'token' | null

export default function SettingsScreen() {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { signedIn, token, gateway, signIn, signOut, saveGateway, deviceNotice } = useAuth()

  const [gatewayDraft, setGatewayDraft] = useState(gateway)
  const [tokenDraft, setTokenDraft] = useState('')
  const [showToken, setShowToken] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')

  const [editing, setEditing] = useState<EditMode>(null)
  const [editGateway, setEditGateway] = useState(gateway)
  const [editToken, setEditToken] = useState('')
  const [editError, setEditError] = useState('')

  const version = Constants.expoConfig?.version ?? '0.1.0'

  async function connect() {
    const origin = normalizeGateway(gatewayDraft)
    const secret = tokenDraft.trim()
    if (!origin || !secret) {
      setError('请填写网关地址和令牌')
      return
    }
    setBusy(true)
    setError('')
    try {
      await api.list(origin, secret, 1)
      await signIn(origin, secret)
      router.replace('/')
    } catch (caught) {
      setError(errorMessage(caught))
    } finally {
      setBusy(false)
    }
  }

  function openEdit(mode: EditMode) {
    setEditing(mode)
    setEditGateway(gateway)
    setEditToken('')
    setEditError('')
  }

  async function saveEdit() {
    setEditError('')
    try {
      if (editing === 'gateway') {
        await saveGateway(editGateway)
        setEditing(null)
        return
      }
      if (editing === 'token') {
        const secret = editToken.trim()
        if (!secret) {
          setEditError('请填写新令牌')
          return
        }
        await api.list(gateway, secret, 1)
        await signIn(gateway, secret)
        setEditing(null)
      }
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) {
        setEditError('令牌无效或没有访问权限')
      } else {
        setEditError(errorMessage(caught))
      }
    }
  }

  async function leave() {
    await signOut()
    setTokenDraft('')
    setError('')
  }

  const connectionEditor = editing ? {
    title: editing === 'gateway' ? '更换网关' : '更换令牌',
    close: () => setEditing(null),
    content: (
      <ScrollView
        key={editing}
        style={{ flexShrink: 1 }}
        contentContainerStyle={{ paddingHorizontal: 16, gap: 12 }}
        keyboardShouldPersistTaps="handled"
      >
        {editing === 'gateway' ? (
          <TextInput
            value={editGateway}
            onChangeText={setEditGateway}
            placeholder="https://host:8443"
            placeholderTextColor={c.muted}
            autoCapitalize="none"
            autoCorrect={false}
            keyboardType="url"
            style={[
              styles.input,
              { color: c.text, backgroundColor: c.sidebar, borderColor: c.border },
            ]}
          />
        ) : (
          <TextInput
            value={editToken}
            onChangeText={setEditToken}
            placeholder="新令牌"
            placeholderTextColor={c.muted}
            autoCapitalize="none"
            autoCorrect={false}
            secureTextEntry
            style={[
              styles.input,
              { color: c.text, backgroundColor: c.sidebar, borderColor: c.border },
            ]}
          />
        )}
        {editError ? <Text style={[styles.error, { color: c.danger }]}>{editError}</Text> : null}
        <Pressable
          onPress={() => void saveEdit()}
          style={({ pressed }) => [
            styles.primary,
            { backgroundColor: c.accent, opacity: pressed ? 0.82 : 1 },
          ]}
        >
          <Text style={[styles.primaryText, { color: c.accentText }]}>保存</Text>
        </Pressable>
        {editing === 'token' ? (
          <Text style={[styles.hintText, { color: c.muted }]}>保存前会用新令牌读取一次会话，确认权限正确。</Text>
        ) : null}
      </ScrollView>
    ),
  } : null

  return (
    <View style={{ flex: 1, backgroundColor: c.sidebar }}>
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
        {signedIn && router.canGoBack() ? (
          <Pressable
            onPress={() => router.back()}
            hitSlop={8}
            style={styles.iconButton}
            accessibilityRole="button"
            accessibilityLabel="关闭"
          >
            <X size={21} color={c.text} strokeWidth={1.8} />
          </Pressable>
        ) : (
          <View style={styles.iconButton} />
        )}
        <Text style={[styles.headerTitle, { color: c.text }]}>设置</Text>
        <View style={styles.iconButton} />
      </View>

      {!!deviceNotice && <Text style={{ color: c.warning, paddingHorizontal: 16 }}>{deviceNotice}</Text>}
      {signedIn ? (
        <SignedIn
          gateway={gateway}
          token={token}
          version={version}
          onEdit={openEdit}
          connectionEditor={connectionEditor}
          onLeave={() => void leave()}
        />
      ) : (
        <ScrollView
          contentContainerStyle={styles.loginContent}
          keyboardShouldPersistTaps="handled"
        >
          <View style={[styles.mark, { backgroundColor: c.accent }]}>
            <Text style={[styles.markText, { color: c.accentText }]}>1A</Text>
          </View>
          <Text style={[styles.loginTitle, { color: c.text }]}>oneAgent</Text>
          <Text style={[styles.lead, { color: c.muted }]}>
            手机只读取会话和发送消息，agent 仍然跑在你的机器上。
          </Text>

          <Text style={[styles.label, { color: c.muted }]}>网关</Text>
          <TextInput
            value={gatewayDraft}
            onChangeText={setGatewayDraft}
            placeholder="https://host:8443"
            placeholderTextColor={c.muted}
            autoCapitalize="none"
            autoCorrect={false}
            keyboardType="url"
            style={[
              styles.input,
              { color: c.text, backgroundColor: c.canvas, borderColor: c.border },
            ]}
          />

          <Text style={[styles.label, { color: c.muted }]}>网关令牌</Text>
          <View
            style={[
              styles.inputRow,
              { backgroundColor: c.canvas, borderColor: c.border },
            ]}
          >
            <TextInput
              value={tokenDraft}
              onChangeText={setTokenDraft}
              placeholder="[gateway.tokens] 里的 secret"
              placeholderTextColor={c.muted}
              secureTextEntry={!showToken}
              autoCapitalize="none"
              autoCorrect={false}
              style={[styles.rowInput, { color: c.text }]}
            />
            <Pressable onPress={() => setShowToken((shown) => !shown)} hitSlop={8}>
              {showToken ? (
                <EyeOff size={17} color={c.muted} strokeWidth={1.7} />
              ) : (
                <Eye size={17} color={c.muted} strokeWidth={1.7} />
              )}
            </Pressable>
          </View>

          {error ? <Text style={[styles.error, { color: c.danger }]}>{error}</Text> : null}

          <Pressable
            onPress={() => void connect()}
            disabled={busy}
            style={({ pressed }) => [
              styles.primary,
              { backgroundColor: c.accent, opacity: pressed || busy ? 0.82 : 1 },
            ]}
          >
            {busy ? (
              <ActivityIndicator size="small" color={c.accentText} />
            ) : (
              <Text style={[styles.primaryText, { color: c.accentText }]}>连接</Text>
            )}
          </Pressable>

          <View style={[styles.hint, { backgroundColor: c.canvas, borderColor: c.border }]}>
            <Text style={[styles.hintText, { color: c.muted }]}>
              自签证书需要先信任：iPhone 在「设置 → 通用 → VPN 与设备管理」安装网关 CA 并完全信任；模拟器可执行
              xcrun simctl keychain booted add-root-cert ~/.config/oneagent/gateway.pem。
            </Text>
          </View>
        </ScrollView>
      )}

    </View>
  )
}

async function testNotification() {
  try {
    Alert.alert('通知测试', await sendTestNotification())
  } catch (caught) {
    Alert.alert('通知测试失败', errorMessage(caught))
  }
}

type SettingsGroup = 'connection' | 'usage' | 'notifications' | 'appearance' | 'automation' | 'about'

// The top level is an index, not the settings themselves. Each group opens a
// second-level sheet, so the page stays short however many machines report in.
const settingsGroups: { id: SettingsGroup; title: string }[] = [
  { id: 'connection', title: '连接与机器' },
  { id: 'usage', title: '用量与价格' },
  { id: 'notifications', title: '通知' },
  { id: 'appearance', title: '外观' },
  { id: 'automation', title: '自动化' },
  { id: 'about', title: '关于' },
]

function SignedIn({
  gateway,
  token,
  version,
  onEdit,
  connectionEditor,
  onLeave,
}: {
  gateway: string
  token: string
  version: string
  onEdit: (mode: EditMode) => void
  connectionEditor: { title: string; close: () => void; content: ReactNode } | null
  onLeave: () => void
}) {
  const { c } = useTheme()
  const { scope } = useGatewayFeed()
  const notifications = useNotificationSettings()
  const [group, setGroup] = useState<SettingsGroup | null>(null)
  const details: Record<SettingsGroup, string> = {
    connection: '网关、令牌、设备与工作空间',
    usage: '近 7 天花费与 token',
    notifications: notifications.prefs.enabled ? notifications.status : '已关闭',
    appearance: '主题跟随系统',
    automation: '定时任务',
    about: `版本 ${version}`,
  }
  return (
    <>
      <ScrollView contentContainerStyle={{ padding: 16, gap: 18, paddingBottom: 40 }}>
        <View
          style={[
            styles.card,
            { backgroundColor: c.canvas, borderColor: c.border, padding: 14 },
          ]}
        >
          <View style={{ flexDirection: 'row', alignItems: 'center', gap: 8 }}>
            <View
              style={{
                width: 8,
                height: 8,
                borderRadius: 4,
                backgroundColor: c.success,
              }}
            />
            {/* The token is stored; the groups below say whether the gateway
                actually answers. */}
            <Text style={{ color: c.text, fontSize: 15, fontWeight: '600' }}>已登录</Text>
          </View>
          <Text style={{ color: c.muted, fontSize: 12, marginTop: 6 }} numberOfLines={1}>
            {gateway}
          </Text>
        </View>

        <Section title="设置">
          {settingsGroups.map((item) => (
            <Row
              key={item.id}
              label={item.title}
              value={details[item.id]}
              onPress={() => setGroup(item.id)}
            />
          ))}
        </Section>

        <Pressable
          onPress={onLeave}
          style={({ pressed }) => [
            styles.card,
            {
              backgroundColor: c.canvas,
              borderColor: c.border,
              flexDirection: 'row',
              alignItems: 'center',
              justifyContent: 'center',
              gap: 8,
              paddingVertical: 13,
              opacity: pressed ? 0.7 : 1,
            },
          ]}
        >
          <LogOut size={16} color={c.danger} strokeWidth={1.8} />
          <Text style={{ color: c.danger, fontSize: 14 }}>退出登录</Text>
        </Pressable>

        <Text style={[styles.hintText, { color: c.muted, textAlign: 'center' }]}>
          令牌保存在系统钥匙串，不写入普通存储。
        </Text>
      </ScrollView>

      <Sheet
        visible={group !== null}
        onClose={connectionEditor?.close ?? (() => setGroup(null))}
        title={connectionEditor?.title ?? settingsGroups.find((item) => item.id === group)?.title}
      >
        {connectionEditor?.content ?? (
          <ScrollView style={{ maxHeight: 560 }} contentContainerStyle={{ paddingBottom: 12 }}>
            {group === 'connection' ? (
              <>
                <SheetSection>
                  <Row label="网关地址" value={gateway} onPress={() => onEdit('gateway')} />
                  <Row label="令牌" value={`•••••••• ${token.slice(-4)}`} onPress={() => onEdit('token')} />
                </SheetSection>
                {scope ? (
                  <View style={{ paddingHorizontal: 8, paddingTop: 12 }}>
                    <FleetPanels key={scope} gateway={gateway} token={token} />
                  </View>
                ) : null}
              </>
            ) : null}

            {group === 'usage' ? (
              <View style={{ paddingHorizontal: 8 }}>
                <UsagePanel gateway={gateway} token={token} />
              </View>
            ) : null}

            {group === 'notifications' ? (
              <SheetSection>
                <Row label="系统通知" value={notifications.prefs.enabled ? notifications.status : '关闭'}
                  onPress={supportsSystem ? () => notifications.change({ ...notifications.prefs, enabled: !notifications.prefs.enabled }) : undefined} />
                <Row label="预览会话标题" value={notifications.prefs.preview ? '会话标题可见' : '只显示状态'}
                  onPress={() => notifications.change({ ...notifications.prefs, preview: !notifications.prefs.preview })} />
                <Row label="发送测试通知" value="验证系统权限" onPress={() => void testNotification()} />
                {supportsSystem && notifications.status === '系统权限未开启' ? (
                  <Row label="打开系统设置" value="允许通知" onPress={() => void Linking.openSettings()} />
                ) : null}
              </SheetSection>
            ) : null}

            {group === 'appearance' ? (
              <SheetSection>
                <Row label="主题" value="跟随系统" />
              </SheetSection>
            ) : null}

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
      <Text style={{ color: c.text, fontSize: 14 }}>{label}</Text>
      <Text
        style={{ color: c.muted, fontSize: 12, flexShrink: 1, textAlign: 'right' }}
        numberOfLines={1}
      >
        {value}
      </Text>
      {onPress ? <ChevronRight size={15} color={c.muted} strokeWidth={1.7} /> : null}
    </View>
  )
  if (!onPress) return body
  return (
    <Pressable onPress={onPress} style={({ pressed }) => ({ opacity: pressed ? 0.65 : 1 })}>
      {body}
    </Pressable>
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
    width: 36,
    height: 36,
    alignItems: 'center',
    justifyContent: 'center',
  },
  loginContent: {
    flexGrow: 1,
    justifyContent: 'center',
    paddingHorizontal: 24,
    paddingVertical: 24,
    gap: 8,
  },
  mark: {
    width: 56,
    height: 56,
    borderRadius: 14,
    alignItems: 'center',
    justifyContent: 'center',
    alignSelf: 'center',
  },
  markText: {
    fontSize: 21,
    fontWeight: '700',
    letterSpacing: -0.5,
  },
  loginTitle: {
    fontSize: 24,
    fontWeight: '700',
    textAlign: 'center',
    marginTop: 6,
  },
  lead: {
    fontSize: 13,
    lineHeight: 20,
    textAlign: 'center',
    marginBottom: 14,
    paddingHorizontal: 8,
  },
  label: {
    fontSize: 12,
    marginTop: 6,
  },
  input: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    paddingHorizontal: 12,
    paddingVertical: 11,
    fontSize: 14,
  },
  inputRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    paddingHorizontal: 12,
  },
  rowInput: {
    flex: 1,
    paddingVertical: 11,
    fontSize: 14,
  },
  primary: {
    minHeight: 44,
    borderRadius: 10,
    alignItems: 'center',
    justifyContent: 'center',
    marginTop: 8,
  },
  primaryText: {
    fontSize: 15,
    fontWeight: '600',
  },
  error: {
    fontSize: 12,
    lineHeight: 17,
    marginTop: 4,
  },
  hint: {
    marginTop: 12,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
    padding: 12,
  },
  hintText: {
    fontSize: 11,
    lineHeight: 17,
  },
  card: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 10,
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
    minHeight: 46,
    paddingHorizontal: 12,
    borderBottomWidth: StyleSheet.hairlineWidth,
  },
})
