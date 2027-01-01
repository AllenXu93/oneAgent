import { useCallback, useEffect, useState } from 'react'
import { ActivityIndicator, Alert, ScrollView, Text, View } from 'react-native'
import { Redirect, router, useLocalSearchParams } from 'expo-router'
import { SafeAreaView } from 'react-native-safe-area-context'

import { PullRequests } from '@/components/PullRequests'
import { WorkflowButton, WorkflowCard, WorkflowInput, useWorkflowJob, workflowLayout } from '@/components/WorkflowControls'
import { api, refOf, type MachineInfo, type MachineStatus, type Ref } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { useTheme } from '@/lib/theme'
import { localScheduleTime, scheduleStart, scheduleStatus, type ScheduleRule, type ScheduleRun } from '@/lib/workflows'

const frequencies = { once: '一次', daily: '每天', weekly: '每周' } as const
const runState: Record<string, string> = {
  queued: '已入队', claiming: '目标机器正在接收', dispatched: '已交给 Agent',
  skipped: '已跳过', failed: '派发失败', expired: '命令已过期', unknown: '结果未确认',
}

export default function WorkflowsScreen() {
  const { token, gateway } = useAuth()
  const { c } = useTheme()
  const { mode, machine, engine, nativeID } = useLocalSearchParams<{
    mode?: string; machine?: string; engine?: string; nativeID?: string
  }>()
  if (!token) return <Redirect href="/settings" />
  const ref = machine && engine && nativeID ? { machine, engine, native_id: nativeID } : undefined
  const pull = mode === 'pull' && ref
  return <SafeAreaView style={{ flex: 1, backgroundColor: c.sidebar }}>
    <View style={[workflowLayout.actions, { paddingHorizontal: 16, paddingVertical: 6, alignItems: 'center' }]}>
      <WorkflowButton label="返回" onPress={() => router.canGoBack() ? router.back() : router.replace('/')} />
      <Text style={{ color: c.text, fontSize: 18, fontWeight: '700' }}>{pull ? 'GitHub PR' : '定时任务'}</Text>
    </View>
    {pull ? <PullRequests gateway={gateway} token={token} session={ref} /> :
      <Schedules gateway={gateway} token={token} session={ref} />}
  </SafeAreaView>
}

function Schedules({ gateway, token, session }: { gateway: string; token: string; session?: Ref }) {
  const { c } = useTheme()
  const { busy, error, run } = useWorkflowJob()
  const [rules, setRules] = useState<ScheduleRule[]>([])
  const [selected, setSelected] = useState<{ id: string; runs: ScheduleRun[] }>()
  const [creating, setCreating] = useState(!!session)
  const [name, setName] = useState('')
  const [prompt, setPrompt] = useState('')
  const [machine, setMachine] = useState('')
  const [workspace, setWorkspace] = useState('')
  const [engine, setEngine] = useState('')
  const [starts, setStarts] = useState(() => scheduleStart())
  const [filter, setFilter] = useState('全部')
  const [loaded, setLoaded] = useState(false)
  const [machines, setMachines] = useState<MachineStatus[]>([])
  const [info, setInfo] = useState<{ name: string; value: MachineInfo }>()
  const catalog = info?.name === machine ? info.value : undefined
  const visible = rules.filter(rule => filter === '全部' || scheduleStatus(rule) === filter)
  const refresh = useCallback(() => {
    void run(async () => {
      setRules(await api.schedules(gateway, token) ?? [])
      setSelected(undefined)
      setLoaded(true)
    })
  }, [gateway, token, run])
  useEffect(() => {
    if (!creating || session) return
    const controller = new AbortController()
    void api.machines(gateway, token, controller.signal).then(rows => {
      if (!controller.signal.aborted) setMachines(rows ?? [])
    }).catch(() => {})
    return () => controller.abort()
  }, [creating, gateway, token, session])

  useEffect(() => {
    if (!creating || session || !machines.some(item => item.machine === machine)) return
    const controller = new AbortController()
    void api.machine(gateway, token, machine, controller.signal).then(value => {
      if (!controller.signal.aborted) setInfo({ name: machine, value })
    }).catch(() => {})
    return () => controller.abort()
  }, [creating, gateway, token, machine, machines, session])

  const [repeat, setRepeat] = useState<ScheduleRule['repeat']>('once')
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
  const sessionID = session ? refOf(session) : undefined

  useEffect(refresh, [refresh])

  function create() {
    void run(async () => {
      const date = localScheduleTime(starts)
      if (!date || date.getTime() <= Date.now()) throw new Error('请填写未来时间，格式为 YYYY-MM-DD HH:mm')
      const rule = await api.createSchedule(gateway, token, {
        name, prompt, repeat, zone, starts_at: date.toISOString(),
        ...(sessionID && session ? { machine: session.machine, session: sessionID } : {
          machine: machine.trim(), workspace: workspace.trim(), engine: engine.trim(),
        }),
      })
      setRules(current => [rule, ...current])
      setCreating(false)
      setName('')
      setPrompt('')
      setStarts(scheduleStart())
      setFilter('全部')
    })
  }

  function change(rule: ScheduleRule, action: 'pause' | 'resume' | 'delete') {
    const update = () => void run(async () => {
      const updated = await api.changeSchedule(gateway, token, rule.id, action)
      setRules(current => current.flatMap(item => item.id === rule.id ? updated ? [updated] : [] : [item]))
      if (action === 'delete' && selected?.id === rule.id) setSelected(undefined)
    })
    if (action !== 'delete') update()
    else Alert.alert('删除定时任务？', rule.name, [
      { text: '返回', style: 'cancel' }, { text: '删除', style: 'destructive', onPress: update },
    ])
  }

  return <ScrollView contentContainerStyle={workflowLayout.body} keyboardShouldPersistTaps="handled">
    <View style={workflowLayout.actions}>
      <WorkflowButton label={creating ? '收起表单' : '新建任务'} disabled={busy} onPress={() => setCreating(value => !value)} />
      <WorkflowButton label="刷新" disabled={busy} onPress={refresh} />
      {busy && <ActivityIndicator color={c.accent} />}
    </View>
    {error && <Text accessibilityRole="alert" style={{ color: c.danger }}>{error}</Text>}
    {creating && <WorkflowCard>
      <Text style={{ color: c.text, fontSize: 17, fontWeight: '700' }}>新建定时任务</Text>
      <WorkflowInput label="任务名" value={name} onChangeText={setName} editable={!busy} />
      {sessionID ? <Text style={{ color: c.muted }}>在当前会话继续 · {session?.machine}</Text> : <>
        <WorkflowInput label="机器" value={machine} onChangeText={value => {
          setMachine(value); setWorkspace(''); setEngine('')
        }} editable={!busy} />
        <View style={workflowLayout.actions}>
          {machines.map(item => <WorkflowButton key={item.machine} label={item.machine}
            selected={item.machine === machine} disabled={busy} onPress={() => {
              if (machine !== item.machine) { setMachine(item.machine); setWorkspace(''); setEngine('') }
            }} />)}
        </View>
        <WorkflowInput label="工作空间" value={workspace} onChangeText={setWorkspace} editable={!busy} />
        <View style={workflowLayout.actions}>
          {catalog?.workspaces?.map(item => <WorkflowButton key={item.key} label={item.name || item.key}
            selected={workspace === (item.name || item.key)} disabled={busy} onPress={() => setWorkspace(item.name || item.key)} />)}
        </View>
        <WorkflowInput label="Agent CLI" value={engine} onChangeText={setEngine} placeholder="codex" editable={!busy} />
        <View style={workflowLayout.actions}>
          {catalog?.clis?.filter(item => item.installed).map(item => <WorkflowButton key={item.cli} label={item.cli}
            selected={engine === item.cli} disabled={busy} onPress={() => setEngine(item.cli)} />)}
        </View>
      </>}
      <WorkflowInput label="发送给 Agent 的指令" value={prompt} onChangeText={setPrompt} multiline editable={!busy} />
      <WorkflowInput label={`首次运行 · ${zone}`} value={starts} onChangeText={setStarts}
        placeholder="YYYY-MM-DD HH:mm" editable={!busy} />
      <View style={workflowLayout.actions}>
        <WorkflowButton label="一小时后" disabled={busy} onPress={() => setStarts(scheduleStart())} />
        <WorkflowButton label="明早 9 点" disabled={busy} onPress={() => setStarts(scheduleStart(true))} />
      </View>
      <View style={workflowLayout.actions}>
        {(Object.keys(frequencies) as ScheduleRule['repeat'][]).map(item => <WorkflowButton key={item}
          label={frequencies[item]} disabled={busy} selected={item === repeat} onPress={() => setRepeat(item)} />)}
      </View>
      <WorkflowButton label="保存定时任务" disabled={busy || (!sessionID && (!machine.trim() || !workspace.trim() || !engine.trim())) || !name.trim() || !prompt.trim() || !starts.trim()} onPress={create} />
    </WorkflowCard>}
    {loaded && <ScrollView horizontal showsHorizontalScrollIndicator={false} contentContainerStyle={{ gap: 8 }}>
      {['全部', '待运行', '已暂停', '已结束'].map(item => <WorkflowButton key={item}
        label={item + ' ' + (item === '全部' ? rules.length : rules.filter(rule => scheduleStatus(rule) === item).length)}
        selected={filter === item} onPress={() => setFilter(item)} />)}
    </ScrollView>}
    {loaded && !busy && !visible.length && <WorkflowCard>
      <Text style={{ color: c.muted }}>{rules.length ? '此分类暂无任务' : '暂无定时任务，可从会话菜单安排下一次执行。'}</Text>
    </WorkflowCard>}
    {visible.map(rule => <WorkflowCard key={rule.id}>
      <View style={{ flexDirection: 'row', alignItems: 'center', gap: 10 }}>
        <Text style={{ flex: 1, color: c.text, fontWeight: '700', fontSize: 16 }}>{rule.name}</Text>
        <Text style={{ color: scheduleStatus(rule) === '待运行' ? c.accent : c.muted }}>{scheduleStatus(rule)}</Text>
      </View>
      <Text style={{ color: c.muted }}>{frequencies[rule.repeat]} · {rule.next_at && !rule.paused ? '下次 ' : '首次 '}
        {new Date(rule.next_at && !rule.paused ? rule.next_at : rule.starts_at).toLocaleString(undefined, { timeZone: rule.zone })} · {rule.zone}</Text>
      <Text selectable style={{ color: c.muted }} numberOfLines={selected?.id === rule.id ? undefined : 1}>
        {rule.session || [rule.machine, rule.workspace, rule.engine].join(' · ')}
      </Text>
      <Text selectable style={{ color: c.text, lineHeight: 21 }} numberOfLines={selected?.id === rule.id ? undefined : 2}>{rule.prompt}</Text>
      <View style={workflowLayout.actions}>
        <WorkflowButton label={rule.paused ? '恢复' : '暂停'} disabled={busy || (!rule.paused && !rule.next_at)} onPress={() => change(rule, rule.paused ? 'resume' : 'pause')} />
        <WorkflowButton label={selected?.id === rule.id ? '收起' : '运行记录'} disabled={busy}
          onPress={() => selected?.id === rule.id ? setSelected(undefined) : void run(async () =>
          setSelected({ id: rule.id, runs: await api.scheduleRuns(gateway, token, rule.id) ?? [] }))} />
        <WorkflowButton label="删除" disabled={busy} danger onPress={() => change(rule, 'delete')} />
      </View>
      {selected?.id === rule.id && (selected.runs.length ? selected.runs.map(item =>
        <Text key={item.scheduled_at} style={{ color: c.text }}>
          {new Date(item.scheduled_at).toLocaleString()} · {runState[item.state] ?? item.state}{item.detail ? ` · ${item.detail}` : ''}
        </Text>) : <Text style={{ color: c.muted }}>暂无运行记录</Text>)}
    </WorkflowCard>)}
  </ScrollView>
}
