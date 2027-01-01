import { type ReactNode, useCallback, useRef, useState } from 'react'
import {
  AppState, FlatList, KeyboardAvoidingView, Platform, Pressable, ScrollView,
  StyleSheet, Switch, Text, TextInput, View,
} from 'react-native'
import { uuid } from 'expo'
import { router, useFocusEffect } from 'expo-router'
import { SafeAreaView } from 'react-native-safe-area-context'

import { MessageParts } from '@/components/ResultMedia'
import { completionRef } from '@/lib/completions'
import { api, ApiError, errorMessage, type AssistantRequest, type AssistantSnapshot } from '@/lib/api'
import { assistantExcerpt, assistantItemDetail, assistantItemStatus, assistantNotice, assistantRunStatus, assistantStage, assistantTips } from '@/lib/assistantPresentation'
import { AssistantBack } from './AssistantBack'
import { ArrowUp, Search, ChevronLeft, Ellipsis, Plus, Settings, X, type LucideIcon } from 'lucide-react-native'
import { MenuRow, Sheet, SheetSection } from './Sheet'
import { AssistantAvatar, AvatarPicker, randomAvatar } from './AssistantAvatar'
import templates from '../../../../shared/assistantprompts/templates.json'
import { visibleAssistant } from '@/lib/assistantAlerts'
import { notificationScope } from '@/lib/completionDevice'
import { readSecret, writeSecret } from '@/lib/storage'
import { useTheme } from '@/lib/theme'

export function AssistantPanel({ gateway, token, settings, dock, initial, onExit }: {
  onExit?: () => void
  gateway: string; token: string; settings?: boolean; dock?: ReactNode; initial?: AssistantRequest
}) {
  const { c } = useTheme()
  const [hosts, setHosts] = useState<AssistantSnapshot['hosts']>([])
  const [legacy, setLegacy] = useState(false)
  const [picker, setPicker] = useState(false)
  const offered = useRef(false)
  const [cwd, setCwd] = useState('')
  const [page, setPage] = useState<AssistantSnapshot['directory']>()
  const [selected, setSelected] = useState<string | undefined>(initial ? initial.host_id || '' : settings ? '' : undefined)
  const hostKey = 'oneagent.assistant.machine.' + notificationScope(gateway, token)
  const [data, setData] = useState<AssistantSnapshot>()
  const [config, setConfig] = useState<AssistantRequest['config']>()
  const [saved, setSaved] = useState(false)
  const [editing, setEditing] = useState<AssistantSnapshot['profile']>()
  const [newName, setNewName] = useState<string>()
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const [filter, setFilter] = useState<'all' | 'attention' | 'archive'>('all')
  const [search, setSearch] = useState('')
  const [menu, setMenu] = useState(false)
  const [earlier, setEarlier] = useState(false)
  const [avatar, setAvatar] = useState(1)
  const [template, setTemplate] = useState(0)
  const [roleDrafts, setRoleDrafts] = useState<Record<number, string>>({})
  const role = roleDrafts[template] ?? templates[template].body
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const active = useRef<AssistantRequest['op'] | null>(null)
  const polling = useRef(false)
  const generation = useRef(0)
  const [failed, setFailed] = useState<AssistantRequest | null>(null)
  const retry = useRef<AssistantRequest | null>(null)
  const refresh = useRef<AssistantRequest | null>(initial ?? { op: settings ? 'settings' : 'list' })
  const id = data?.thread_id || ''
  const thread = data?.threads.find(t => t.id === id)
  useFocusEffect(useCallback(() => {
    if (!id || editing || earlier || newName !== undefined) return
    const current = { thread: id, host: selected, scope: notificationScope(gateway, token) }
    visibleAssistant.current = current
    return () => { if (visibleAssistant.current === current) visibleAssistant.current = null }
  }, [id, gateway, token, editing, earlier, newName, selected]))
  const draftKey = (thread: string) => (selected || '') + '/' + thread
  const draft = drafts[draftKey(id)] || ''

  const currentAvatar = thread?.avatar
  const currentTitle = thread?.title
  const ask = useCallback(async (request: AssistantRequest, background = false) => {
    if (active.current || (background && polling.current)) return
    polling.current = background
    const seq = ++generation.current
    active.current = background ? null : request.op
    if (!background) {
      setBusy(true)
      setSaved(false)
    }
    const p = { ...request, host_id: request.host_id ?? selected }
    if (p.op === 'send' || p.op === 'create') {
      const last = retry.current
      p.id = last && last.host_id === p.host_id && last.cwd === p.cwd && last.op === p.op && last.thread_id === p.thread_id && last.text === p.text && last.avatar === p.avatar && last.profile?.body === p.profile?.body ? last.id : uuid.v4()
    }
    try {
      if (p.op === 'list') {
        const directory = await api.assistant(gateway, token, { op: 'hosts' }).catch(e => {
          if (e instanceof ApiError && e.status === 404) return { hosts: [], legacy: true }
          throw e
        })
        if (seq !== generation.current) return
        setHosts(directory.hosts || [])
        setLegacy(!!directory.legacy)
        if (p.host_id === undefined) {
          const saved = await readSecret(hostKey).catch(() => undefined)
          if (seq !== generation.current) return
          if (saved) p.host_id = saved === 'legacy' ? '' : saved
          else if (directory.hosts?.length || !directory.legacy) {
            if (!offered.current && directory.hosts?.length) {
              offered.current = true
              setPicker(true)
            }
            setError(directory.hosts?.length ? '请选择运行助理的机器' : '暂无在线机器，请先在目标机器启用助理共享。')
            return
          } else p.host_id = ''
        }
        if (p.host_id !== selected) {
          setSelected(p.host_id)
          setData(undefined)
          setPage(undefined)
          setCwd('')
        }
        if (p.host_id && !directory.hosts?.some(h => h.id === p.host_id)) throw new Error('该机器离线或已停止共享，草稿已保留。')
        if (!p.host_id && !directory.legacy) throw new Error('原共享助理不可用，请选择运行机器。')
      }
      const out = await api.assistant(gateway, token, p)
      if (p.host_id && p.host_id !== out.host?.id) throw new Error('目标机器不匹配，请刷新')
      if (p.op === 'list' && !background && seq === generation.current) void writeSecret(hostKey, p.host_id || 'legacy').catch(() => {})
      if (seq !== generation.current) return
      retry.current = null
      setFailed(null)
      setError('')
      if (p.op === 'directories') {
        setPage(out.directory)
        return
      }
      if (p.op === 'profile' || p.op === 'save_profile') {
        if (!out.profile || out.thread_id !== p.thread_id) throw new Error('请升级助理服务后再编辑')
        setEditing(p.op === 'profile' ? out.profile : undefined)
        if (p.op === 'profile' && out.profile.file === 'agent.md') {
          setAvatar(currentAvatar || 1)
          setNewName(currentTitle || '')
        } else if (p.op === 'save_profile') {
          setNewName(undefined)
          if (p.text) setData(prev => prev && ({ ...prev, threads: prev.threads.map(t => t.id === p.thread_id
            ? { ...t, title: p.text!, avatar: p.avatar } : t) }))
        }
        refresh.current = p.op === 'profile' ? null : { op: 'open', thread_id: out.thread_id }
        return
      }
      if (!background && !(p.op === 'list' && newName !== undefined)) { setNewName(undefined); setEditing(undefined) }
      setData(out)
      setEarlier(!!p.before)
      if (!background) {
        setMenu(false)
        if (p.op === 'create') { setFilter('all'); setSearch('') }
        setConfig(out.settings && { ...out.settings, api_key: '' })
        setSaved(p.op === 'save')
      }
      if (p.op === 'send' && out.enabled) {
        const key = (p.host_id || '') + '/' + out.thread_id
        setDrafts(old => old[key]?.trim() === p.text ? { ...old, [key]: '' } : old)
      }
      refresh.current = out.settings || p.before || (p.op === 'list' && newName !== undefined) ? null :
        out.thread_id ? { op: 'open', thread_id: out.thread_id } : { op: 'list' }
    } catch (e) {
      if (seq !== generation.current) return
      setError(e instanceof ApiError && e.status === 404 ? '当前网关尚未接入助理服务。请检查网关版本及助理配置。' : errorMessage(e))
      retry.current = p.op === 'save' || p.op === 'save_profile' ? null : p
      setFailed(retry.current)
      refresh.current = p.op === 'list' && newName === undefined ? p : null
    } finally {
      if (seq === generation.current) {
        setBusy(false)
        active.current = null
        polling.current = false
      }
    }
  }, [gateway, token, currentAvatar, currentTitle, hostKey, newName, selected])

  const delay = data?.threads.some(t => (!id || t.id === id) && (t.pending || t.active_runs)) ? 1500 : 5000
  useFocusEffect(useCallback(() => {
    if (refresh.current) void ask(refresh.current, refresh.current.op !== 'settings')
    const timer = setInterval(() => {
      if (AppState.currentState === 'active' && refresh.current) void ask(refresh.current, true)
    }, delay)
    return () => clearInterval(timer)
  }, [ask, delay]))

  const input = [styles.input, { color: c.text, borderColor: c.border, backgroundColor: c.input }]
  const form = newName !== undefined || !!editing
  const list = !id && !config && !form && !settings
  const leave = () => {
    if (menu) return setMenu(false)
    if (picker) return setPicker(false)
    // A slow read should never hold navigation hostage. Avoid dropping
    // the receipt of a write or resending a message while it is pending.
    if (active.current && !['open', 'list', 'profile', 'directories', 'settings'].includes(active.current)) return
    active.current = null
    setBusy(false)
    generation.current++
    polling.current = false
    setFailed(null)
    setError('')
    setSaved(false)
    if (form) {
      setEditing(undefined)
      setNewName(undefined)
      setPage(undefined)
      refresh.current = id ? { op: 'open', thread_id: id } : { op: 'list' }
    } else if ((id && !initial) || (config && !settings) || (initial && !id && !dock && !router.canGoBack())) {
      setConfig(undefined)
      setEarlier(false)
      setData(old => old && { ...old, thread_id: '', messages: [], overview: undefined, more: false })
      refresh.current = { op: 'list' }
      void ask(refresh.current, true)
    } else if (dock && onExit) onExit()
    else if (router.canGoBack()) router.back()
    else router.replace('/')
  }
  const browse = (path = '', cursor?: string) => void ask({ op: 'directories', cwd: path, cursor })
  const machinePicker = (
    <Sheet visible={picker} onClose={() => setPicker(false)} title="运行机器">
      <SheetSection>
        {[...(hosts || []), ...(legacy ? [{ id: '', machine: '原共享助理' }] : [])].map(h =>
          <MenuRow key={h.id || 'legacy'} label={h.machine} detail={h.id === selected ? '当前选择' : h.id ? '设备 ' + h.id.slice(0, 6) : '切换到原服务'}
            onPress={() => { setPicker(false); void ask({ op: 'list', host_id: h.id }) }} />)}
      </SheetSection>
    </Sheet>
  )
  const machine = data?.host?.machine || (selected === '' ? '原共享助理' : '选择机器')
  const save = () => {
    const identity = newName !== undefined ? { text: newName.trim(), avatar } : {}
    void ask(editing ? { op: 'save_profile', thread_id: id, profile: editing, ...identity }
      : { op: 'create', cwd, ...identity, profile: { file: 'agent.md', body: role } })
  }
  const edit = (file: 'agent.md' | 'memory.md') => {
    setMenu(false)
    void ask({ op: 'profile', thread_id: id, profile: { file } })
  }
  const modelField = (key: 'name' | 'url' | 'model' | 'api_key', label: string, hint = '') => config && (
    <View style={{ gap: 7 }}>
      <Text style={{ color: c.muted }}>{label}</Text>
      <TextInput value={config[key]} secureTextEntry={key === 'api_key'} style={input} editable={!busy}
        autoCapitalize="none" autoCorrect={false} autoComplete="off" placeholder={hint} placeholderTextColor={c.muted}
        onChangeText={v => { setSaved(false); setConfig({ ...config, [key]: v }) }} />
    </View>
  )

  return (
    <SafeAreaView edges={dock && list ? ['top','left','right'] : undefined} style={{ flex: 1, backgroundColor: c.canvas }}>
      <AssistantBack screen={form ? 'edit' : config ? 'settings' : id || 'list'}
        back={dock || form || (id && !initial) || (config && !settings) ? leave : undefined}>
      <KeyboardAvoidingView style={styles.screen} behavior={Platform.OS === 'ios' ? 'padding' : undefined}>
        <View style={styles.row}>
          {(!list || !dock || onExit) && <IconButton icon={form ? X : ChevronLeft} label={form ? '取消' : '返回'} busy={false} onPress={leave} />}
          {!form && thread && <AssistantAvatar avatar={thread.avatar} size={30} />}
          <View style={{ flex: 1, gap: 3 }}>
          <Text numberOfLines={1} style={[styles.heading, { color: c.text }]}>
            {form ? (editing ? newName !== undefined ? '编辑助理' : '长期记忆' : '创建助理') : config || settings ? '助理设置' : thread?.title || '助理'}
          </Text>
          {thread && !form && <Text numberOfLines={1} ellipsizeMode="middle" style={{ color: c.muted, fontSize: 12 }}>
            {[machine, thread.cwd].filter(Boolean).join(' · ')}
          </Text>}
          </View>
          {form && <Action busy={busy} label={editing ? '保存' : '创建'} primary disabled={newName !== undefined && (!newName.trim() || !data?.enabled || !!page)} onPress={save} />}
          {!form && thread && <IconButton icon={Ellipsis} label="更多" busy={busy} onPress={() => setMenu(true)} />}
          {list && !selected && data && <IconButton icon={Settings} label="助理设置" busy={busy} onPress={() => void ask({ op: 'settings' })} />}
          {list && data?.enabled && <IconButton icon={Plus} label="创建助理" busy={busy} onPress={() => {
            refresh.current = null
            generation.current++
            polling.current = false
            setCwd(''); setPage(undefined)
            setNewName('')
            setAvatar(randomAvatar())
            setTemplate(0)
            setRoleDrafts({})
          }} />}
        </View>
        {machinePicker}
        {list && (!!hosts?.length || !!selected) && <View style={styles.row}>
          <Action busy={busy} label={machine + '  ▾'} onPress={() => setPicker(true)} />
          {data?.host && <Text numberOfLines={1} style={{ flex: 1, color: c.muted }}>{data.host.model}{!data.host.ready && ' · 请在目标机配置模型'}</Text>}
        </View>}
        {!!error && <View style={styles.row}>
          <Text style={{ flex: 1, color: c.danger }}>{error}</Text>
          {failed && <Action busy={busy} label="重试" onPress={() => void ask(failed)} />}
        </View>}
        {form ? (
          <ScrollView contentContainerStyle={styles.form} keyboardShouldPersistTaps="handled">
            {!editing && newName !== undefined && <View style={{ gap: 9 }}>
              {!!hosts?.length && <Action busy={busy} label={'运行机器 · ' + machine + '  ▾'} onPress={() => setPicker(true)} />}
              {data?.host && <>
                <Text style={{ color: c.muted }}>机器默认模型 · {data.host.model}{!data.host.ready && '（尚未配置或启用）'}</Text>
                <Text style={{ color: c.text }}>{cwd || '助理专用目录'}</Text>
                <View style={styles.row}>
                  <Action label="浏览目录" busy={busy} onPress={() => browse()} />
                  {!!cwd && <Action label="专用目录" busy={busy} onPress={() => { setCwd(''); setPage(undefined) }} />}
                </View>
                {page && <>
                  <Text style={{ color: c.muted }}>{page.path || '允许浏览的目录'}</Text>
                  <View style={[styles.row, { flexWrap: 'wrap' }]}>
                    {!!page.path && <Action label="上一级" busy={busy} onPress={() => browse(page.parent)} />}
                    {!!page.path && <Action label="使用此目录" busy={busy} primary onPress={() => { setCwd(page.path); setPage(undefined) }} />}
                    <Action label="收起" busy={busy} onPress={() => setPage(undefined)} />
                  </View>
                  {page.entries.map(name => <Pressable key={name} accessibilityRole="button" disabled={busy}
                    onPress={() => browse(page.path ? page.path + '/' + name : name)} style={{ paddingVertical: 10 }}>
                    <Text style={{ color: c.accent }}>{name}  ›</Text></Pressable>)}
                  {!!page.next && <Action label="下一页" busy={busy} onPress={() => browse(page.path, page.next)} />}
                </>}
                <Text style={{ color: c.muted }}>{cwd ? '仅查询目标机此目录和子目录的会话。' : '专用目录不读取项目会话。跟进项目时请选择工作目录。'}</Text>
              </>}
              <Text style={{ color: c.text, fontWeight: '600' }}>角色模板</Text>
              <View style={{ flexDirection: 'row', flexWrap: 'wrap', gap: 6 }}>
                {templates.map((item, i) => (
                  <Pressable key={item.label} accessibilityRole="button" accessibilityState={{ selected: template === i }}
                    disabled={busy} onPress={() => {
                      if (!newName.trim() || newName === templates[template].name) setNewName(item.name)
                      setTemplate(i)
                    }}
                    style={{ paddingVertical: 9, paddingHorizontal: 11, borderRadius: 10, backgroundColor: template === i ? c.tint : c.bubble }}>
                    <Text style={{ color: template === i ? c.accent : c.text, fontWeight: template === i ? '600' : '400' }}>{item.label}</Text>
                  </Pressable>
                ))}
              </View>
              <Text style={{ color: c.muted, fontSize: 13, lineHeight: 19 }}>
                {templates[template].example ? '创建后可以说「' + templates[template].example + '」' : '留空使用默认角色。创建后，在对话中指定要跟进的会话或提醒时间。'}
              </Text>
            </View>}
            {newName !== undefined && <>
              <AvatarPicker avatar={avatar} change={n => { if (!busy) setAvatar(n) }} />
              <TextInput style={input} value={newName} editable={!busy} onChangeText={setNewName} maxLength={80} accessibilityLabel="助理名称" placeholder="助理名称" placeholderTextColor={c.muted} />
            </>}
            <Text style={{ color: c.text }}>{newName !== undefined ? '系统提示词 · agent.md' : '长期记忆 · memory.md'}</Text>
            <TextInput key={editing?.file ?? template} multiline editable={!busy} style={[input, { minHeight: 170, textAlignVertical: 'top' }]} value={editing?.body ?? role}
              placeholder={newName !== undefined ? '描述这位助理的职责、关注点和汇报方式' : '需要长期记住的偏好'}
              placeholderTextColor={c.muted} onChangeText={body => editing ? setEditing({ ...editing, body }) : setRoleDrafts(old => ({ ...old, [template]: body }))} />
            <Text style={{ color: c.muted }}>每位助理的对话、记忆和提醒独立。内容会发送给模型，请勿填写密钥。</Text>
          </ScrollView>
        ) : config ? (
          <ScrollView contentContainerStyle={styles.form} keyboardShouldPersistTaps="handled">
            <View style={styles.row}>
              <Text style={[styles.heading, { color: c.text }]}>启用助理</Text>
              <Switch accessibilityLabel="启用助理" value={config.enabled} disabled={busy}
                onValueChange={enabled => { setSaved(false); setConfig({ ...config, enabled }) }} />
            </View>
            <Text style={{ color: c.muted }}>连接同一共享助理的设备共用设置。提问与查询结果会发到指定的模型服务。</Text>
            {modelField('name', '昵称')}
            {modelField('url', 'API 根地址 · OpenAI Chat Completions')}
            {modelField('model', '模型')}
            {modelField('api_key', 'API Key', config.key_set ? '已设置，留空保留。更换地址需重填' : '未设置，仅支持 /help 等命令')}
            <Action busy={busy} label="保存设置" onPress={() => void ask({ op: 'save', config })} primary />
            {saved && <Text style={{ color: c.success }}>已保存</Text>}
          </ScrollView>
        ) : !data?.enabled ? (
          <Text style={{ color: c.muted }}>{busy || (!data && !error) ? '连接中…' : error ? '' : data?.host ? '请在目标机器启用助理。' : '助理已关闭。打开设置即可启用。'}</Text>
        ) : thread ? (
          <>
            <Sheet visible={menu} onClose={() => setMenu(false)} title={thread.title || '助理'}>
              <SheetSection>
                {!thread.archived && <>
                  <MenuRow label="编辑助理" detail="头像、名称和系统提示词" onPress={() => edit('agent.md')} />
                  <MenuRow label="编辑记忆" detail="memory.md" onPress={() => edit('memory.md')} />
                </>}
                <MenuRow label={thread.archived ? '恢复助理' : '归档助理'} onPress={() => {
                  setMenu(false)
                  void ask({ op: thread.archived ? 'restore' : 'archive', thread_id: id })
                }} />
              </SheetSection>
            </Sheet>
            {!data.overview?.runs?.count && !!assistantRunStatus(thread) && (
              <Text style={{ color: c.muted }}>{assistantRunStatus(thread)}</Text>
            )}
            {(data.more || earlier) && <View style={styles.row}>
              {data.more && <Action busy={busy} label="更早消息" onPress={() => void ask({ op: 'open', thread_id: id, before: data.messages[0].seq })} />}
              {earlier && <Action busy={busy} label="回到最新" onPress={() => void ask({ op: 'open', thread_id: id })} />}
            </View>}
            <View style={{ flex: 1 }}>
              <FlatList key={id} keyboardDismissMode={Platform.OS === 'ios' ? 'interactive' : 'on-drag'} inverted={data.messages.length > 0} style={{ flex: 1 }} keyboardShouldPersistTaps="handled"
                data={[...data.messages].reverse()} keyExtractor={m => m.id}
                ListEmptyComponent={<View style={{ gap: 10, paddingTop: 42 }}>
                  <Text style={[styles.heading, { color: c.text }]}>{thread.archived ? '暂无消息' : '想先做什么？'}</Text>
                  {!thread.archived && !draft && ['按工作区总结今天的进展', '列出需要我处理的待办', '哪些会话还在等我回复？'].map(text =>
                    <Pressable key={text} accessibilityRole="button" accessibilityLabel={text}
                      style={({ pressed }) => [styles.suggestion, { backgroundColor: pressed ? c.pressed : c.surface, borderColor: c.border }]}
                      onPress={() => setDrafts(old => ({ ...old, [draftKey(id)]: text }))}>
                      <Text style={{ color: c.text }}>{text}</Text>
                    </Pressable>)}
                </View>}
                renderItem={({ item }) => {
                  const notice = assistantNotice(item)
                  return (
                    <View style={[styles.turn, !!notice && { borderTopWidth: 1, borderColor: c.border, paddingTop: 14 }]}>
                      {notice ? <Text selectable style={{ color: c.accent, fontWeight: '600' }}>{notice}</Text> :
                        <Text selectable style={[styles.question, { color: c.text, backgroundColor: c.bubble }]}>{item.text}</Text>}
                      <Text style={{ color: c.muted, fontSize: 12 }}>{thread.title}{item.at > 0 ? ' · ' + new Date(item.at).toLocaleString() : ''}</Text>
                      <AssistantResponse message={item} />
                    </View>
                  )
                }} />
              {!earlier && !thread.archived && <Overview key={id} overview={data.overview} />}
            </View>
            {!earlier && !thread.archived && <View style={[styles.composer, { backgroundColor: c.input, borderColor: c.border }]}>
              <TextInput accessibilityLabel="发送给助理" multiline style={[styles.message, { color: c.text }]} maxLength={8000}
                placeholder="问进展、记待办、设提醒…" placeholderTextColor={c.muted} value={draft}
                onChangeText={v => setDrafts(old => ({ ...old, [draftKey(id)]: v }))} />
              <Pressable accessibilityRole="button" accessibilityLabel="发送" disabled={busy || !draft.trim()}
                style={({ pressed }) => [styles.send, { backgroundColor: c.accent, opacity: busy || !draft.trim() ? 0.35 : pressed ? 0.7 : 1 }]}
                onPress={() => void ask({ op: 'send', thread_id: id, text: draft.trim() })}>
                <ArrowUp color={c.accentText} size={21} />
              </Pressable>
            </View>}
          </>
        ) : (
          <>
            <View style={[styles.search, { backgroundColor: c.input }]}>
              <Search size={17} color={c.muted} />
              <TextInput accessibilityLabel="搜索助理" value={search} onChangeText={setSearch}
                placeholder="搜索助理或最近回复" placeholderTextColor={c.muted} returnKeyType="search"
                style={{ flex: 1, color: c.text, fontSize: 16, minHeight: 44 }} clearButtonMode="while-editing" />
              {!!search && Platform.OS !== 'ios' && <IconButton label="清空搜索" icon={X} busy={false} onPress={() => setSearch('')} />}
            </View>
            <View style={[styles.filters, { backgroundColor: c.input }]}>
              {([['all', '全部'], ['attention', '需处理'], ['archive', '已归档']] as const).map(([key, label]) => {
                const count = data.threads.filter(t => !!t.archived === (key === 'archive') &&
                  (key !== 'attention' || t.attention || t.waiting_runs)).length
                return <Pressable key={key} accessibilityRole="tab" accessibilityLabel={label} accessibilityState={{ selected: filter === key }}
                  onPress={() => setFilter(key)} style={[styles.filter, filter === key && { backgroundColor: c.surface }]}>
                  <Text numberOfLines={1} style={{ color: filter === key ? c.accent : c.muted, fontWeight: '600' }}>{label}{count ? ' ' + count : ''}</Text>
                </Pressable>
              })}
            </View>
            <FlatList keyboardShouldPersistTaps="handled" keyboardDismissMode="on-drag"
              refreshing={busy && !id} onRefresh={() => void ask({ op: 'list' })}
              data={data.threads.filter(t =>
                !!t.archived === (filter === 'archive') && (filter !== 'attention' || t.attention || t.waiting_runs)
                && [t.title, t.preview, drafts[draftKey(t.id)]].join(' ').toLowerCase().includes(search.trim().toLowerCase()))}
              keyExtractor={t => t.id}
              ListEmptyComponent={<Text style={{ color: c.muted, textAlign: 'center', marginTop: 48 }}>
                {search ? '没有匹配的助理' : filter === 'archive' ? '暂无已归档助理' :
                  filter === 'attention' ? '暂时没有要处理的事项' : '点右上角的 ＋ 创建第一个助理'}
              </Text>}
              renderItem={({ item }) => {
                const savedDraft = drafts[draftKey(item.id)]
                const date = new Date(item.updated)
                const time = date.toDateString() === new Date().toDateString()
                  ? date.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
                  : date.toLocaleDateString([], { month: 'short', day: 'numeric' })
                const status = [assistantRunStatus(item), item.attention && '需处理 ' + item.attention,
                  item.todo_count && '待办 ' + item.todo_count, item.watch_count && '监听 ' + item.watch_count,
                  item.next_alarm && '提醒 ' + new Date(item.next_alarm).toLocaleString(), item.pending && '回复中…'].filter(Boolean).join(' · ')
                return <Pressable accessibilityRole="button" disabled={busy} onPress={() => void ask({ op: 'open', thread_id: item.id })}
                  style={({ pressed }) => [styles.thread, { borderColor: c.border, backgroundColor: pressed ? c.pressed : c.canvas }]}>
                  <AssistantAvatar avatar={item.avatar} size={44} />
                  <View style={{ flex: 1, gap: 5 }}>
                    <View style={styles.row}>
                      <Text numberOfLines={1} style={{ flex: 1, color: c.text, fontWeight: '600', fontSize: 16 }}>{item.title || '新助理'}</Text>
                      <Text style={{ color: c.muted, fontSize: 12 }}>{time}</Text>
                    </View>
                    <Text numberOfLines={2} style={{ color: c.muted, lineHeight: 20 }}>
                      {!!savedDraft && <Text style={{ color: c.accent }}>草稿 · </Text>}
                      {savedDraft || item.preview || item.cwd || '开始对话'}
                    </Text>
                    {!!status && <Text style={{ color: item.attention || item.waiting_runs ? c.accent : c.muted, fontSize: 12 }}>{status}</Text>}
                  </View>
                </Pressable>
              }} />
          </>
        )}
      </KeyboardAvoidingView>
      </AssistantBack>
      {list && dock}
    </SafeAreaView>
  )
}

function AssistantResponse({ message }: { message: AssistantSnapshot['messages'][number] }) {
  const { c } = useTheme()
  const [expanded, setExpanded] = useState(false)
  const [original, setOriginal] = useState(false)
  const excerpt = assistantExcerpt(message)
  const inCard = !!excerpt && message.sources?.length === 1 && !!completionRef(message.sources[0].ref)
  const steps = message.operations || []
  const failed = steps.some(step => step.status === 'failed')
  return (
    <>
      {message.pending && <Text style={{ color: c.muted }}>{assistantStage(message)}</Text>}
      {!message.pending && steps.length > 0 &&
        <Pressable accessibilityRole="button" accessibilityState={{ expanded }} onPress={() => setExpanded(!expanded)}>
          <Text style={{ color: failed ? c.danger : c.muted, paddingVertical: 5 }}>
            {expanded ? '收起操作' : '查看 ' + steps.length + ' 步操作' + (failed ? ' · 有未成功的操作' : '')}
          </Text>
        </Pressable>}
      {(message.pending || expanded) && steps.length > 0 &&
        <View style={{ gap: 7, backgroundColor: c.bubble, padding: 12, borderRadius: 12 }}>
          {steps.map((step, index) => (
            <Text key={index} style={{ fontSize: 13, color: step.status === 'failed' ? c.danger : c.text }}>
              {step.status === 'completed' ? '✓ ' : step.status === 'failed' ? '! ' : '… '}{step.label}{step.detail && ' · ' + step.detail}
            </Text>
          ))}
        </View>}
      {!message.pending && (message.status === 'failed'
        ? <Text selectable style={{ color: c.danger }}>{message.reply}</Text>
        : excerpt ? (!inCard && <Text selectable style={{ color: c.text }}>{excerpt}</Text>)
        : <MessageParts text={original ? message.reply : message.reading || message.reply} />)}
      {message.sources?.map(source => {
        const ref = completionRef(source.ref)
        if (!ref) return null
        const title = source.title || ref.machine + ' · ' + ref.engine
        return <Pressable key={source.ref} accessibilityRole="link"
          style={{ gap: 8, borderColor: c.border, borderWidth: 1, padding: 12, borderRadius: 12 }}
          onPress={() => router.push({ pathname: '/session', params: { ...ref, title } })}>
          <View style={styles.row}>
            <Text numberOfLines={1} style={{ flex: 1, color: c.text, fontWeight: '600' }}>{title}</Text>
            <Text style={{ color: c.accent }}>打开会话 ›</Text>
          </View>
          {inCard && <Text style={{ color: c.text, lineHeight: 22 }}>{excerpt}</Text>}
        </Pressable>
      })}
      {!excerpt && !!message.reading && <Pressable accessibilityRole="button" onPress={() => setOriginal(!original)}>
        <Text style={{ color: c.accent, paddingVertical: 5 }}>{original ? '返回易读版' : '查看原文与引用'}</Text>
      </Pressable>}
    </>
  )
}

function Overview({ overview }: Pick<AssistantSnapshot, 'overview'>) {
  const { c } = useTheme()
  const [expanded, setExpanded] = useState('')
  const tips = assistantTips(overview, true)
  if (!tips.length) return null
  const total = tips.reduce((count, tip) => count + tip.count, 0)
  const selected = expanded ? tips.find(t => t.key === expanded) ?? tips[0] : undefined
  const toggle = () => setExpanded(selected ? '' : (tips.find(t => t.count) ?? tips[0]).key)
  if (!selected) {
    return (
      <Pressable accessibilityRole="button" accessibilityLabel={'展开助理工具箱，共 ' + total + ' 项'}
        accessibilityState={{ expanded: false }} onPress={toggle}
        style={[styles.counter, { backgroundColor: c.input, borderColor: c.border }]}>
        <Text style={{ color: c.accent, fontWeight: '600' }}>◇  {total}  ⌄</Text>
      </Pressable>
    )
  }
  return (
    <View style={[styles.overview, { backgroundColor: c.input, borderColor: c.border }]}>
      <View style={styles.row}>
        <Text style={{ flex: 1, color: c.text, fontWeight: '600' }}>助理工具箱 · {total} 项</Text>
        <Pressable accessibilityRole="button" accessibilityState={{ expanded: true }} onPress={toggle} hitSlop={8}>
          <Text style={{ color: c.accent, padding: 6 }}>收起</Text>
        </Pressable>
      </View>
      <ScrollView horizontal style={{ flexGrow: 0, flexShrink: 0 }} showsHorizontalScrollIndicator={false} keyboardShouldPersistTaps="handled" contentContainerStyle={{ gap: 6 }}>
        {tips.map(tip => (
          <Pressable key={tip.key} accessibilityRole="button" accessibilityState={{ expanded: selected === tip }}
            onPress={() => setExpanded(tip.key)}
            style={{ paddingVertical: 8, paddingHorizontal: 10, borderRadius: 14, backgroundColor: c.bubble }}>
            <Text style={{ fontSize: 13, color: selected === tip ? c.accent : c.text }}>{tip.label}</Text>
          </Pressable>
        ))}
      </ScrollView>
      <ScrollView style={{ maxHeight: 220 }} keyboardShouldPersistTaps="handled" contentContainerStyle={{ gap: 7 }}>
        {!selected.count && <Text style={{ color: c.muted }}>暂无记录</Text>}
        {selected.items.map(item => (
          <View key={item.id} style={styles.row}>
            <Text style={{ color: c.accent, fontSize: 12, backgroundColor: c.bubble, borderRadius: 6, padding: 5 }}>{item.id}</Text>
            <View style={{ flex: 1, gap: 3 }}>
              <Text style={{ color: c.text, fontSize: 13 }} numberOfLines={2}>{item.label}</Text>
              {!!assistantItemDetail(item) && <Text style={{ color: c.muted, fontSize: 11 }}>{assistantItemDetail(item)}</Text>}
            </View>
            <Text style={{ color: item.failed ? c.danger : c.muted, fontSize: 12, maxWidth: 90 }}>{assistantItemStatus(item)}</Text>
          </View>
        ))}
        {selected.count > selected.items.length && (
          <Text style={{ color: c.muted, fontSize: 12 }}>另有 {selected.count - selected.items.length} 项 · 可以问我「{selected.command}」</Text>
        )}
      </ScrollView>
    </View>
  )
}

function IconButton({ label, onPress, icon: Icon, busy }: { label: string; onPress: () => void; icon: LucideIcon; busy: boolean }) {
  const { c } = useTheme()
  return <Pressable accessibilityRole="button" accessibilityLabel={label} disabled={busy} onPress={onPress} hitSlop={5}
    style={({ pressed }) => ({ padding: 7, borderRadius: 10, backgroundColor: pressed ? c.pressed : 'transparent' })}>
    <Icon size={20} color={c.text} />
  </Pressable>
}

function Action({ label, onPress, primary, disabled, busy }: {
  label: string; onPress: () => void; primary?: boolean; disabled?: boolean; busy: boolean
}) {
  const { c } = useTheme()
  return (
    <Pressable accessibilityRole="button" disabled={busy || disabled} onPress={onPress}
      style={({ pressed }) => [styles.button, { backgroundColor: primary ? c.accent : c.bubble,
        opacity: pressed || busy || disabled ? 0.52 : 1 }]}>
      <Text style={{ color: primary ? c.accentText : c.text, fontWeight: '600' }}>{label}</Text>
    </Pressable>
  )
}

const styles = StyleSheet.create({
  counter: { position: 'absolute', top: 4, right: 4, borderRadius: 18, minWidth: 60, minHeight: 36,
    borderWidth: 1, paddingHorizontal: 10, justifyContent: 'center', alignItems: 'center', elevation: 4, zIndex: 1 },
  overview: { position: 'absolute', top: 4, right: 4, left: 4, maxHeight: '96%', borderWidth: 1,
    gap: 8, padding: 12, borderRadius: 16, elevation: 6, zIndex: 1 },
  screen: { flex: 1, padding: 14, gap: 14 },
  row: { flexDirection: 'row', gap: 8, alignItems: 'center' },
  heading: { fontSize: 19, fontWeight: '700' },
  suggestion: { borderWidth: StyleSheet.hairlineWidth, padding: 15, borderRadius: 16 },
  composer: { flexDirection: 'row', alignItems: 'flex-end', padding: 6, borderRadius: 24, borderWidth: 1, gap: 6 },
  message: { flex: 1, minHeight: 42, maxHeight: 144, fontSize: 16, paddingHorizontal: 9, paddingVertical: 10 },
  send: { width: 42, height: 42, borderRadius: 21, alignItems: 'center', justifyContent: 'center' },
  form: { gap: 18, paddingBottom: 36 },
  button: { minHeight: 34, justifyContent: 'center', alignItems: 'center', paddingHorizontal: 11, borderRadius: 10 },
  input: { minHeight: 44, padding: 12, borderRadius: 14, borderWidth: 1, fontSize: 16 },
  turn: { gap: 10, paddingVertical: 14 },
  question: { alignSelf: 'flex-end', maxWidth: '87%', fontSize: 16, padding: 12, borderRadius: 15, lineHeight: 22 },
  search: { flexDirection: 'row', gap: 9, paddingHorizontal: 13, alignItems: 'center', borderRadius: 15 },
  filters: { flexDirection: 'row', borderRadius: 13, padding: 3 },
  filter: { flex: 1, minHeight: 38, alignItems: 'center', justifyContent: 'center', borderRadius: 10 },
  thread: { flexDirection: 'row', paddingVertical: 15, gap: 12, borderBottomWidth: StyleSheet.hairlineWidth },
})
