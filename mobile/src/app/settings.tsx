import { useEffect, useMemo, useState, type ReactNode } from 'react'
import {
  ActivityIndicator,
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
import { Sheet } from '@/components/Sheet'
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
import { relative, shortPath, tokenCount, workspaceKey } from '@/lib/format'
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

      <Sheet
        visible={editing !== null}
        onClose={() => setEditing(null)}
        title={editing === 'gateway' ? '更换网关' : '更换令牌'}
      >
        <View style={{ paddingHorizontal: 16, gap: 12 }}>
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
          <Text style={[styles.hintText, { color: c.muted }]}>
            {editing === 'token' ? '保存前会用新令牌读取一次会话，确认权限正确。' : ''}
          </Text>
        </View>
      </Sheet>
    </View>
  )
}

function SignedIn({
  gateway,
  token,
  version,
  onEdit,
  onLeave,
}: {
  gateway: string
  token: string
  version: string
  onEdit: (mode: EditMode) => void
  onLeave: () => void
}) {
  const { c } = useTheme()
  const { scope } = useGatewayFeed()
  const notifications = useNotificationSettings()
  return (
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
          {/* The token is stored; the panels below say whether the gateway
              actually answers. */}
          <Text style={{ color: c.text, fontSize: 15, fontWeight: '600' }}>已登录</Text>
        </View>
        <Text style={{ color: c.muted, fontSize: 12, marginTop: 6 }} numberOfLines={1}>
          {gateway}
        </Text>
      </View>

      <Section title="通用">
        <Row label="系统通知" value={notifications.prefs.enabled ? notifications.status : '关闭'}
          onPress={supportsSystem ? () => notifications.change({ ...notifications.prefs, enabled: !notifications.prefs.enabled }) : undefined} />
        <Row label="预览会话标题" value={notifications.prefs.preview ? '已开启' : '关闭'}
          onPress={() => notifications.change({ ...notifications.prefs, preview: !notifications.prefs.preview })} />
      </Section>

      <Section title="连接">
        <Row label="网关地址" value={gateway} onPress={() => onEdit('gateway')} />
        <Row label="令牌" value={`•••••••• ${token.slice(-4)}`} onPress={() => onEdit('token')} />
      </Section>

      {scope ? <FleetPanels key={scope} gateway={gateway} token={token} /> : null}

      <Section title="自动化">
        <Row label="定时任务" value="" onPress={() => router.push('/workflows')} />
      </Section>

      <Section title="关于">
        <Row label="版本" value={version} />
        <Row label="主题" value="跟随系统" />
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
  const [usage, setUsage] = useState<UsageRow[]>([])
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
    const from = new Date(Date.now() - 30 * 86_400_000)
    void api.usage(gateway, token, from).then(rows => {
      if (alive) setUsage(rows)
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

  const models = useMemo(() => {
    const groups = new Map<
      string,
      { model: string; machine: string; calls: number; input: number; output: number; cache: number }
    >()
    for (const row of usage) {
      const machine = row.machine ?? ''
      const key = `${row.model}\u0000${machine}`
      let group = groups.get(key)
      if (!group) {
        group = { model: row.model, machine, calls: 0, input: 0, output: 0, cache: 0 }
        groups.set(key, group)
      }
      group.calls += row.calls ?? 0
      group.input += row.input ?? 0
      group.output += row.output ?? 0
      group.cache += (row.cache_read ?? 0) + (row.cache_write ?? 0)
    }
    return [...groups.values()].sort(
      (a, b) => b.input + b.output - (a.input + a.output),
    )
  }, [usage])

  const total = useMemo(
    () =>
      models.reduce(
        (sum, row) => ({
          calls: sum.calls + row.calls,
          input: sum.input + row.input,
          output: sum.output + row.output,
          cache: sum.cache + row.cache,
        }),
        { calls: 0, input: 0, output: 0, cache: 0 },
      ),
    [models],
  )

  if (loading && machines.length === 0) {
    return <ActivityIndicator style={{ marginVertical: 24 }} color={c.muted} />
  }

  return (
    <>
      {error ? <Text style={[styles.error, { color: c.danger }]}>{error}</Text> : null}

      <Section title="机器">
        {machines.length === 0 ? (
          <Row label="还没有机器" value="" />
        ) : (
          machines.map((machine) => (
            <Row
              key={machine.machine}
              label={machine.machine}
              value={`${machine.online ? '在线' : '离线'} · ${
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

      <Section title="用量 · 近 30 天">
        {models.length === 0 ? (
          <Row label="还没有用量" value="" />
        ) : (
          <>
            <Row
              label="合计"
              value={`${total.calls} 次 · ${tokenCount(total.input)} in / ${tokenCount(
                total.output,
              )} out`}
            />
            {models.map((row) => (
              <Row
                key={`${row.model}:${row.machine}`}
                label={row.model}
                value={`${row.machine || '未知机器'} · ${row.calls} 次 · ${tokenCount(
                  row.input,
                )}/${tokenCount(row.output)}/${tokenCount(row.cache)}`}
              />
            ))}
          </>
        )}
      </Section>
    </>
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
