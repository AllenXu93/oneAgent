import { useEffect, useState } from 'react'
import { Alert, ScrollView, Text, View } from 'react-native'
import { Redirect, router, useLocalSearchParams } from 'expo-router'
import { SafeAreaView } from 'react-native-safe-area-context'

import { PullRequests } from '@/components/PullRequests'
import { WorkflowButton, WorkflowCard, WorkflowInput, useWorkflowJob, workflowLayout } from '@/components/WorkflowControls'
import { api, refOf, type Ref } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { useTheme } from '@/lib/theme'
import { localScheduleTime, type ScheduleRule, type ScheduleRun } from '@/lib/workflows'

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
  const [starts, setStarts] = useState('')
  const [repeat, setRepeat] = useState<ScheduleRule['repeat']>('once')
  const zone = Intl.DateTimeFormat().resolvedOptions().timeZone
  const sessionID = session ? refOf(session) : undefined

  useEffect(() => { void run(async () => setRules(await api.schedules(gateway, token))) }, [gateway, token, run])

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
      setStarts('')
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
      <WorkflowButton label={creating ? '收起表单' : '新建任务'} onPress={() => setCreating(value => !value)} />
      <WorkflowButton label="刷新" disabled={busy} onPress={() => void run(async () => setRules(await api.schedules(gateway, token)))} />
    </View>
    {error && <Text accessibilityRole="alert" style={{ color: c.danger }}>{error}</Text>}
    {creating && <WorkflowCard>
      <WorkflowInput label="任务名" value={name} onChangeText={setName} editable={!busy} />
      {sessionID ? <Text style={{ color: c.muted }}>在当前会话继续 · {session?.machine}</Text> : <>
        <WorkflowInput label="机器" value={machine} onChangeText={setMachine} editable={!busy} />
        <WorkflowInput label="工作空间" value={workspace} onChangeText={setWorkspace} editable={!busy} />
        <WorkflowInput label="Agent CLI" value={engine} onChangeText={setEngine} placeholder="codex" editable={!busy} />
      </>}
      <WorkflowInput label="发送给 Agent 的指令" value={prompt} onChangeText={setPrompt} multiline editable={!busy} />
      <WorkflowInput label={`首次运行 · ${zone}`} value={starts} onChangeText={setStarts}
        placeholder="YYYY-MM-DD HH:mm" editable={!busy} />
      <View style={workflowLayout.actions}>
        {(Object.keys(frequencies) as ScheduleRule['repeat'][]).map(item => <WorkflowButton key={item}
          label={frequencies[item]} selected={item === repeat} onPress={() => setRepeat(item)} />)}
      </View>
      <WorkflowButton label="保存定时任务" disabled={busy || !name.trim() || !prompt.trim() || !starts.trim()} onPress={create} />
    </WorkflowCard>}
    {!busy && !rules.length && <Text style={{ color: c.muted }}>还没有定时任务</Text>}
    {rules.map(rule => <WorkflowCard key={rule.id}>
      <Text style={{ color: c.text, fontWeight: '700', fontSize: 16 }}>{rule.name}</Text>
      <Text style={{ color: c.muted }}>{rule.machine} · {frequencies[rule.repeat]} · {rule.zone}</Text>
      <Text style={{ color: c.muted }}>{rule.paused ? '已暂停' : rule.next_at ? '下次 · ' + new Date(rule.next_at).toLocaleString() : '没有下次运行'}</Text>
      <View style={workflowLayout.actions}>
        <WorkflowButton label={rule.paused ? '恢复' : '暂停'} disabled={busy || !rule.next_at} onPress={() => change(rule, rule.paused ? 'resume' : 'pause')} />
        <WorkflowButton label="运行记录" disabled={busy} onPress={() => void run(async () =>
          setSelected({ id: rule.id, runs: await api.scheduleRuns(gateway, token, rule.id) }))} />
        <WorkflowButton label="删除" disabled={busy} danger onPress={() => change(rule, 'delete')} />
      </View>
      {selected?.id === rule.id && (selected.runs.length ? selected.runs.map(item =>
        <Text key={item.scheduled_at} style={{ color: c.text }}>
          {new Date(item.scheduled_at).toLocaleString()} · {runState[item.state] ?? item.state}{item.detail ? ` · ${item.detail}` : ''}
        </Text>) : <Text style={{ color: c.muted }}>暂无运行记录</Text>)}
    </WorkflowCard>)}
  </ScrollView>
}
