import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import {
  Alert,
  Image,
  Keyboard,
  KeyboardAvoidingView,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Text,
  TextInput,
  View,
} from 'react-native'
import { Redirect, router, useFocusEffect, useLocalSearchParams } from 'expo-router'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { Bot, ChevronDown, ChevronLeft, FolderOpen, History, Monitor } from 'lucide-react-native'

import { Composer } from '@/components/Composer'
import { ModelEffortSheets, type ModelPicker } from '@/components/ModelEffortSheets'
import { DirectoryPicker, MachinePicker } from '@/components/LocationPicker'
import { directoryChoices, directoryName } from '@/lib/directories'
import { useGatewayFeed } from '@/lib/gatewayStream'
import { MenuRow, Sheet, SheetSection } from '@/components/Sheet'
import { ApiError, api, errorMessage, type MachineInfo, type MachineStatus, type Session } from '@/lib/api'
import { incompatibleSetting, selectNewEngine } from '@/lib/sessionControls'
import { useAuth } from '@/lib/auth'
import { notificationScope } from '@/lib/completionDevice'
import { effortLabel } from '@/lib/format'
import type { DraftImage } from '@/lib/imageDrafts'
import { prepareSend, type PendingSend, type Accepted } from '@/lib/pendingSend'
import { PendingDelivery, usePendingDelivery } from '@/components/PendingDelivery'
import { saveSessionSpeed, supportsFast, type SessionSpeed } from '@/lib/session-speed'
import { useTheme } from '@/lib/theme'

const emptySessions: Session[] = []

export default function NewSessionScreen() {
  const { gateway, token, changingConnection } = useAuth()
  if (changingConnection) return <Redirect href="/" />
  if (!token) return <Redirect href="/settings" />
  const scope = notificationScope(gateway, token)
  return <NewConversation key={scope} scope={scope} />
}

function NewConversation({ scope }: { scope: string }) {
  const { c } = useTheme()
  const insets = useSafeAreaInsets()
  const { token, gateway, signOut, isCurrentConnection } = useAuth()

  const { machine: preferred } = useLocalSearchParams<{ machine?: string }>()
  const { list, groups } = useGatewayFeed()
  const sessions = list?.sessions ?? emptySessions
  const [location, setLocation] = useState<'machine' | 'directory' | null>(null)
  const [inventory, setInventory] = useState<MachineStatus[]>()
  const [catalog, setCatalog] = useState<{ machine: string; info: MachineInfo }>()
  const [showAgents, setShowAgents] = useState(false)
  const [picker, setPicker] = useState<ModelPicker>(null)
  const [machine, setMachine] = useState('')
  const [suggestion, setSuggestion] = useState('claude')
  const [choice, setChoice] = useState<string>()
  const [cwd, setCwd] = useState('')
  const [model, setModel] = useState('')
  const [effort, setEffort] = useState('')
  const [serviceTier, setServiceTier] = useState<SessionSpeed | ''>('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const focused = useRef(false)
  useFocusEffect(useCallback(() => {
    focused.current = true
    return () => { focused.current = false }
  }, []))
  const delivery = usePendingDelivery(scope, undefined, (draft, accepted) => void finishCreate(draft, accepted), setError)
  const recovering = !!(delivery.recovery || delivery.readError)
  const frozen = busy || recovering || delivery.checking
  const creating = useRef(false)

  useEffect(() => {
    const controller = new AbortController()
    void api.machines(gateway, token, controller.signal).then(items => {
      if (!controller.signal.aborted) setInventory(items ?? [])
    }).catch(error => {
      if (controller.signal.aborted) return
      if (error instanceof ApiError && error.status === 401) void signOut()
      else setInventory([])
    })
    return () => controller.abort()
  }, [gateway, token, signOut])

  const machines = useMemo(
    () => Array.from(new Set([...(inventory ?? []).map(item => item.machine), ...sessions.map(session => session.machine)])),
    [inventory, sessions],
  )

  // Resolve once. Live feed updates must never redirect a draft to another machine.
  if (!machine) {
    const initial = typeof preferred === 'string' && preferred
      ? machines.find(name => name === preferred)
      : inventory && (inventory.find(item => item.online)?.machine || machines[0])
    if (initial) setMachine(initial)
  }

  useEffect(() => {
    const name = machine.trim()
    if (!name || !token) return
    const controller = new AbortController()
    void api.machine(gateway, token, name, controller.signal).then(info => {
      if (controller.signal.aborted) return
      setCatalog({ machine: name, info })
    }).catch(error => {
      if (!controller.signal.aborted && error instanceof ApiError && error.status === 401) void signOut()
    })
    return () => controller.abort()
  }, [gateway, token, machine, signOut])

  const info = catalog?.machine === machine.trim() ? catalog.info : undefined
  const engines = useMemo(() => {
    if (info?.clis?.length) return info.clis.filter(cli => cli.installed).map(cli => cli.cli)
    const pool = machine ? sessions.filter((session) => session.machine === machine) : sessions
    return Array.from(new Set(pool.map((session) => session.engine))).sort()
  }, [sessions, machine, info])
  const noEngine = !!info?.clis?.length && !engines.length
  const engine = selectNewEngine(suggestion, choice, info?.clis)
  const unavailable = !!info?.clis?.length && !engines.includes(engine)
  const modelCatalog = info?.models?.[engine]
  const models = modelCatalog?.models ?? []
  const selectedModel = models.find(item => item.id === (model || modelCatalog?.default))
  const cliEfforts = info?.clis?.find(cli => cli.cli === engine)?.capabilities?.efforts ?? []
  const efforts = selectedModel?.efforts?.length ? selectedModel.efforts : cliEfforts
  const canFast = engine === 'codex' && supportsFast(modelCatalog, model)

  const dirs = useMemo(
    () => directoryChoices(machine, sessions, groups, info?.workspaces),
    [machine, sessions, groups, info],
  )
  const online = inventory?.find(item => item.machine === machine)?.online

  function openLocation(which: 'machine' | 'directory') {
    Keyboard.dismiss()
    setLocation(!machine ? 'machine' : which)
  }

  function pickMachine(name: string) {
    if (name === machine) return
    setMachine(name)
    setCatalog(undefined)
    setCwd('')
    const next = sessions.find((session) => session.machine === name)?.engine
    setSuggestion(next || 'claude')
    pickEngine(undefined)
  }

  function pickEngine(value: string | undefined) {
    setChoice(value)
    setModel('')
    setEffort('')
    setServiceTier('')
    setPicker(null)
  }

  function back() {
    if (router.canGoBack()) router.back()
    else router.replace('/')
  }

  async function create(text: string, _queue: boolean, images: DraftImage[]) {
    if (creating.current || frozen) return false
    if (!machine || !cwd) {
      openLocation('directory')
      return false
    }
    if (unavailable || !engine.trim()) {
      setShowAgents(true)
      return false
    }
    if (incompatibleSetting(effort.trim(), efforts)) {
      setError('请为当前模型重新选择思考等级')
      setPicker('effort')
      return false
    }
    const m = machine.trim()
    const e = engine.trim()
    creating.current = true
    setBusy(true)
    setError('')
    try {
      const settings = {
        model: model.trim() || undefined,
        effort: effort.trim() || undefined,
        ...(canFast && serviceTier ? { service_tier: serviceTier } : {}),
      }
      const draft = prepareSend({
        kind: 'create', input: { machine: m, engine: e, cwd, prompt: text, ...settings },
      }, images)
      const accepted = await delivery.send(draft)
      if (!accepted) return false
      await finishCreate(draft, accepted)
      return true
    } catch (caught) {
      if (caught instanceof ApiError && caught.status === 401) void signOut()
      setError(errorMessage(caught))
      return false
    } finally {
      creating.current = false
      setBusy(false)
    }
  }

  async function finishCreate(draft: PendingSend, accepted: Accepted) {
    if (draft.kind !== 'create' || accepted.kind !== 'create') return
    const { result } = accepted
    const { machine: m, engine: e, prompt: text, service_tier } = draft.input
    if (service_tier) {
      const ref = { machine: m, engine: result.engine || e, native_id: result.native_id ?? '' }
      try {
        await saveSessionSpeed(scope, ref, service_tier, result.id)
      } catch {
        if (focused.current && isCurrentConnection()) Alert.alert('会话已启动', '无法保存续聊速度。')
      }
    }
    if (!focused.current || !isCurrentConnection()) return
    if (result.engine && result.native_id) {
      router.replace({
        pathname: '/session',
        params: {
          machine: m,
          engine: result.engine,
          native_id: result.native_id,
          title: result.title ?? (text.slice(0, 60) || '图片会话'),
        },
      })
      return
    }
    Alert.alert('已发送', '会话已在目标机器上启动，稍后会出现在列表里。', [
      { text: '好', onPress: back },
    ])
  }

  const recent = dirs.filter(item => item.recent).slice(0, 2)
  const agent = agentName(engine)
  const button = ({ pressed }: { pressed: boolean }) => [styles.action, { backgroundColor: pressed ? c.hover : 'transparent' }]
  function chooseDirectory(path: string) {
    setCwd(path)
    setLocation(null)
    setError('')
  }

  return (
    <KeyboardAvoidingView style={{ flex: 1, backgroundColor: c.canvas, paddingTop: insets.top }}
      behavior={Platform.OS === 'ios' ? 'padding' : undefined}>
      <View style={styles.header}>
        <Pressable onPress={back} accessibilityRole="button" accessibilityLabel="返回" style={button}>
          <ChevronLeft size={23} color={c.text} />
        </Pressable>
        <Text accessibilityRole="header" style={[styles.title, { color: c.text }]}>新对话</Text>
        <View style={{ width: 44 }} />
      </View>

      <ScrollView style={{ flex: 1 }} contentContainerStyle={styles.empty}
        keyboardShouldPersistTaps="handled" keyboardDismissMode={Platform.OS === 'ios' ? 'interactive' : 'on-drag'}>
        <Image source={require('../../assets/icon.png')} style={styles.logo} accessible={false} />
        <Text accessibilityRole="header" style={[styles.welcome, { color: c.text }]}>想做点什么？</Text>
        {cwd ? (
          <Text selectable style={{ marginTop: 12, color: c.muted, textAlign: 'center', fontSize: 14 }}>{cwd}</Text>
        ) : recent.length ? (
          <View style={styles.suggestions}>
            <Text style={[styles.caption, { color: c.muted }]}>最近使用</Text>
            {recent.map(item => (
              <Pressable key={item.path} disabled={frozen} onPress={() => chooseDirectory(item.path)}
                accessibilityRole="button" accessibilityLabel={'选择工作目录，' + item.path}
                style={({ pressed }) => [styles.suggestion, { backgroundColor: pressed ? c.pressed : 'transparent' }]}>
                <History size={16} color={c.muted} />
                <Text numberOfLines={1} style={{ fontSize: 15, color: c.text, flexShrink: 1 }}>{item.name}</Text>
                <Text numberOfLines={1} ellipsizeMode="middle" style={{ flex: 1, color: c.muted, fontSize: 12, textAlign: 'right' }}>
                  {item.path}
                </Text>
              </Pressable>
            ))}
          </View>
        ) : null}
      </ScrollView>

      <View style={{ paddingBottom: Math.max(insets.bottom, 6) }}>
        {recovering ? (
          <View style={{ padding: 16 }}><PendingDelivery delivery={delivery} /></View>
        ) : null}
        <View style={recovering && { display: 'none' }}>
          <View style={styles.context}>
            <Pressable disabled={frozen} accessibilityRole="button" accessibilityLabel={'选择 Agent，' + agent}
              onPress={() => { Keyboard.dismiss(); setShowAgents(true) }}
              style={({ pressed }) => [button({ pressed }), styles.agent]}>
              <View><Bot size={17} color={c.text} /></View>
              <Text numberOfLines={1} style={[styles.choice, { color: c.text, fontWeight: '600' }]}>{agent}</Text>
              <View><ChevronDown size={13} color={c.muted} /></View>
            </Pressable>
            <Pressable disabled={frozen} accessibilityRole="button" onPress={() => openLocation('machine')}
              accessibilityLabel={['选择机器', machine, online === false ? '离线' : ''].filter(Boolean).join('，')}
              style={({ pressed }) => [button({ pressed }), styles.machine]}>
              <View><Monitor size={16} color={online === false ? c.warning : c.muted} /></View>
              <Text numberOfLines={1} ellipsizeMode="middle" style={[styles.choice, { color: c.muted }]}>{machine || '选择机器'}</Text>
            </Pressable>
            <Pressable disabled={frozen} accessibilityRole="button" accessibilityLabel={'选择工作目录，' + (cwd || '尚未选择')}
              onPress={() => openLocation('directory')} style={({ pressed }) => [button({ pressed }), styles.directory]}>
              <View><FolderOpen size={17} color={c.accent} /></View>
              <Text numberOfLines={1} ellipsizeMode="middle" style={[styles.choice, { color: c.accent }]}>
                {cwd ? directoryName(cwd) : '选择目录'}
              </Text>
              <View><ChevronDown size={13} color={c.accent} /></View>
            </Pressable>
          </View>
          <Composer connection={isCurrentConnection} sending={frozen} canQueue={false} onSend={create}
            error={error || (noEngine ? '这台机器没有可用的 Agent，请切换机器' :
              unavailable ? agent + ' 在此机器上不可用，请重新选择 Agent' : '')}
            notice={online === false ? '机器离线，请确认连接或切换机器' : undefined}
            modelLabel={selectedModel?.name || model || selectedModel?.id || '默认模型'}
            effortLabel={effort ? effortLabel(effort) : undefined}
            fast={canFast ? serviceTier || 'inherited' : undefined}
            onPickSettings={target => { Keyboard.dismiss(); setChoice(engine); setPicker(target) }} />
        </View>
      </View>

      {!frozen && location === 'machine' ? (
        <MachinePicker current={machine} machines={machines} inventory={inventory ?? []}
          onClose={() => setLocation(null)}
          onChoose={name => { pickMachine(name); setLocation(null); setError('') }} />
      ) : null}
      {!frozen && location === 'directory' ? (
        <DirectoryPicker key={machine} machine={machine} current={cwd} choices={dirs}
          onClose={() => setLocation(null)} onChoose={chooseDirectory} />
      ) : null}
      <Sheet visible={showAgents && !frozen} title="选择 Agent" onClose={() => setShowAgents(false)}>
        <ScrollView keyboardShouldPersistTaps="handled">
          <SheetSection>
            {noEngine ? <Text style={{ padding: 14, color: c.muted }}>这台机器没有上报已安装的 Agent。</Text> : null}
            {engines.map(name => (
              <MenuRow key={name} label={agentName(name)} selected={engine === name}
                onPress={() => {
                  if (name !== engine) pickEngine(name)
                  else setChoice(name)
                  setError('')
                  setShowAgents(false)
                }} />
            ))}
            {!info?.clis?.length ? (
              <TextInput value={engine} accessibilityLabel="手动输入引擎" placeholder="手动输入引擎"
                autoCorrect={false} autoCapitalize="none" onChangeText={pickEngine}
                placeholderTextColor={c.muted} style={{ minHeight: 48, paddingHorizontal: 10, color: c.text, fontSize: 16 }} />
            ) : null}
          </SheetSection>
        </ScrollView>
      </Sheet>
      <ModelEffortSheets picker={frozen ? null : picker} models={models} efforts={efforts} model={model} effort={effort}
        allowDefault manual={{ model: setModel, effort: setEffort }}
        speed={canFast ? {
          value: serviceTier,
          onChange: value => { setServiceTier(value); setPicker(null) },
        } : undefined}
        onClose={() => setPicker(null)}
        onEffort={value => { setEffort(value); setError(''); setPicker(null) }}
        onModel={value => {
          const next = models.find(item => item.id === (value || modelCatalog?.default))
          const supported = next?.efforts?.length ? next.efforts : cliEfforts
          setModel(value)
          if (effort && !supported.includes(effort)) setEffort('')
          if (!next?.fast) setServiceTier('')
          setError('')
          setPicker(null)
        }} />
    </KeyboardAvoidingView>
  )
}

function agentName(engine: string) {
  const names: Record<string, string> = { codex: 'Codex', claude: 'Claude', agy: 'Antigravity', pi: 'Pi', grok: 'Grok' }
  return Object.hasOwn(names, engine) ? names[engine] : engine || '选择 Agent'
}

const styles = StyleSheet.create({
  title: { flex: 1, fontSize: 16, fontWeight: '600', textAlign: 'center' },
  header: { paddingHorizontal: 6, flexDirection: 'row', alignItems: 'center', minHeight: 52 },
  action: { flexDirection: 'row', alignItems: 'center', justifyContent: 'center', gap: 6, minWidth: 44, minHeight: 44, borderRadius: 18 },
  empty: { flexGrow: 1, justifyContent: 'center', alignItems: 'center', paddingHorizontal: 26, paddingVertical: 24 },
  logo: { width: 54, height: 54, borderRadius: 16, marginBottom: 18 },
  welcome: { fontSize: 25, fontWeight: '600', textAlign: 'center' },
  suggestions: { width: '100%', maxWidth: 360, marginTop: 32 },
  caption: { fontSize: 13, paddingHorizontal: 10, marginBottom: 4 },
  suggestion: { flexDirection: 'row', alignItems: 'center', gap: 10, minHeight: 48, paddingHorizontal: 10, borderRadius: 14 },
  context: { flexDirection: 'row', alignItems: 'center', paddingHorizontal: 14, gap: 8 },
  choice: { flexShrink: 1, fontSize: 14 },
  agent: { flexShrink: 1, maxWidth: '34%', gap: 4 },
  machine: { flex: 1, gap: 5 },
  directory: { flexShrink: 1, maxWidth: '39%', gap: 4 },
})
