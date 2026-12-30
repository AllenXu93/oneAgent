import { useState } from 'react'
import { Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native'

import { api, errorMessage, type Ref, type TranscriptEvent } from '@/lib/api'
import { hapticError, hapticSuccess } from '@/lib/haptics'
import { useTheme } from '@/lib/theme'

type Question = { id: string; header?: string; question: string; isOther?: boolean; multiSelect?: boolean; prefill?: string; placeholder?: string; options?: { label: string; description?: string }[] }
type AgentAction = {
  id: string
  kind: 'input' | 'tool' | 'permissions' | 'confirm' | 'command' | 'network' | 'files'
  reason?: string
  command?: string
  cwd?: string
  decisions?: string[]
  questions?: Question[]
}
type Item = { turn: string; action: AgentAction }

const labels: Record<string, string> = { skip: '跳过', grantTurn: '仅本轮允许', accept: '允许一次', decline: '拒绝', cancel: '停止本轮' }
const titles = { tool: '需要批准工具调用', permissions: '请求本轮权限', confirm: '请确认', input: '需要补充信息', command: '需要批准命令', files: '需要批准文件修改', network: '需要批准网络访问' }

function pending(events: TranscriptEvent[]): Item[] {
  const turnID = events.findLast(e => !e.imported && e.turn_id)?.turn_id
  if (!turnID) return []
  const actions = new Map<string, Item>()
  for (const e of events) {
    if (e.turn_id !== turnID || e.type !== 'notice' || !e.call_id || e.imported) continue
    if (e.kind === 'agent_action_resolved') actions.delete(e.call_id)
    if (e.kind !== 'agent_action' || typeof e.input !== 'object' || e.input === null) continue
    const a = e.input as AgentAction
    if (a.id !== e.call_id || !Object.hasOwn(titles, a.kind)) continue
    if (a.kind === 'input' ? !Array.isArray(a.questions) : !Array.isArray(a.decisions)) continue
    actions.set(a.id, { turn: turnID, action: a })
  }
  return [...actions.values()]
}

export function AgentActions({ events, gateway, token, session }: {
  events: TranscriptEvent[]
  gateway: string
  token: string
  session: Ref
}) {
  const actions = pending(events)
  if (!actions.length) return null
  return (
    <ScrollView style={styles.list} keyboardShouldPersistTaps="handled">
      {actions.map(item => (
        <ActionCard key={item.turn + ':' + item.action.id} item={item} gateway={gateway} token={token} session={session} />
      ))}
    </ScrollView>
  )
}

function ActionCard({ item, gateway, token, session }: { item: Item; gateway: string; token: string; session: Ref }) {
  const { c } = useTheme()
  const { action, turn } = item
  const [answers, setAnswers] = useState<Record<string, string>>(() =>
    Object.fromEntries((action.questions ?? []).map(q => [q.id, q.prefill ?? ''])))
  const [choices, setChoices] = useState<Record<string, string[]>>({})
  function choose(q: Question, label: string) {
    if (!q.multiSelect) return save(q.id, label)
    setChoices(current => {
      const selected = current[q.id] ?? []
      const next = selected.includes(label) ? selected.filter(value => value !== label) : [...selected, label]
      const updated = { ...current }
      if (next.length) updated[q.id] = next
      else delete updated[q.id]
      return updated
    })
  }
  const [state, setState] = useState<'idle' | 'sending' | 'sent'>('idle')
  const [error, setError] = useState('')
  const questions = action.questions ?? []
  const save = (key: string, value: string) => setAnswers(current => ({ ...current, [key]: value }))

  async function submit(decision?: string) {
    if (state !== 'idle') return
    setState('sending')
    setError('')
    try {
      await api.replyAction(gateway, token, session, turn, action.id, decision ? { decision } : { answers, choices })
      hapticSuccess()
      setState('sent')
    } catch (err) {
      hapticError()
      setError(errorMessage(err))
      setState('idle')
    }
  }

  function button(text: string, trigger: () => void, disabled = state !== 'idle', selected = false) {
    return (
      <Pressable key={text} accessibilityRole="button" accessibilityState={{ disabled, selected }}
        disabled={disabled} onPress={trigger} style={[styles.button, { backgroundColor: selected ? c.accent : c.input, borderColor: c.border }]}>
        <Text style={{ color: selected ? c.accentText : c.text, opacity: disabled ? 0.6 : 1 }}>{text}</Text>
      </Pressable>
    )
  }

  return (
    <View style={[styles.card, { backgroundColor: c.surface, borderColor: c.warning }]}>
      <Text style={{ color: c.text, fontWeight: '600' }}>{titles[action.kind]}</Text>
      {!!action.reason && <Text selectable style={{ color: c.text }}>{action.reason}</Text>}
      {!!action.command && <Text selectable style={{ color: c.text }}><Text style={{ fontWeight: '600' }}>{action.command}</Text></Text>}
      {!!action.cwd && <Text selectable style={{ color: c.muted }}>{action.cwd}</Text>}
      {questions.map(q => (
        <View key={q.id} style={{ gap: 5 }}>
          {!!q.header && <Text style={{ color: c.muted }}>{q.header}</Text>}
          <Text selectable style={{ color: c.text }}>{q.question}{q.multiSelect && '（可多选）'}</Text>
          {!!q.options?.length && <View style={styles.choices}>
            {q.options.map(option => (
              <View key={option.label} style={{ gap: 3, maxWidth: '100%' }}>
                {button(option.label, () => choose(q, option.label), state !== 'idle',
                  q.multiSelect ? choices[q.id]?.includes(option.label) : answers[q.id] === option.label)}
                {!!option.description && <Text style={{ color: c.muted }}>{option.description}</Text>}
              </View>
            ))}
          </View>}
          {(q.isOther || !q.options?.length) && <TextInput
            value={answers[q.id] ?? ''} onChangeText={text => save(q.id, text)} editable={state === 'idle'}
            multiline accessibilityLabel={q.question} placeholder={q.placeholder || "输入回答"} placeholderTextColor={c.muted}
            maxLength={4096} style={[styles.button, { color: c.text, borderColor: c.border }]}
          />}
        </View>
      ))}
      <View style={styles.choices}>
        {action.kind === 'input' && button('提交回答', () => void submit(),
          state !== 'idle' || questions.some(q => !answers[q.id]?.trim() && !choices[q.id]?.length))}
        {action.decisions?.filter(key => Object.hasOwn(labels, key)).map(key => button(labels[key], () => void submit(key)))}
      </View>
      {state !== 'idle' && <Text accessibilityLiveRegion="polite" style={{ color: c.muted }}>
        {state === 'sending' ? '正在提交…' : '已提交，等待智能体确认…'}
      </Text>}
      {!!error && <Text accessibilityLiveRegion="polite" style={{ color: c.danger }}>{error}</Text>}
    </View>
  )
}

const styles = StyleSheet.create({
  list: { flexGrow: 0, maxHeight: 260, paddingHorizontal: 12 },
  card: { borderWidth: StyleSheet.hairlineWidth, borderRadius: 8, padding: 10, gap: 7, marginVertical: 5 },
  choices: { flexDirection: 'row', flexWrap: 'wrap', gap: 6 },
  button: { borderWidth: StyleSheet.hairlineWidth, borderRadius: 6, minHeight: 44, paddingHorizontal: 9, paddingVertical: 6, justifyContent: 'center' },
})
