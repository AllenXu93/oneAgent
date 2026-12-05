import { useState } from 'react'
import { Pressable, ScrollView, StyleSheet, Text, TextInput, View } from 'react-native'

import { api, errorMessage, type Ref, type TranscriptEvent } from '@/lib/api'
import { hapticError, hapticSuccess } from '@/lib/haptics'
import { useTheme } from '@/lib/theme'

type Question = { id: string; header?: string; question: string; isOther?: boolean; options?: { label: string; description?: string }[] }
type AgentAction = {
  id: string
  kind: 'input' | 'command' | 'network' | 'files'
  reason?: string
  command?: string
  cwd?: string
  decisions?: string[]
  questions?: Question[]
}
type Item = { turn: string; action: AgentAction }

const labels: Record<string, string> = { accept: '允许一次', decline: '拒绝', cancel: '停止本轮' }
const titles = { input: '需要补充信息', command: '需要批准命令', files: '需要批准文件修改', network: '需要批准网络访问' }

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
  const [answers, setAnswers] = useState<Record<string, string>>({})
  const [state, setState] = useState<'idle' | 'sending' | 'sent'>('idle')
  const [error, setError] = useState('')
  const questions = action.questions ?? []
  const save = (key: string, value: string) => setAnswers(current => ({ ...current, [key]: value }))

  async function submit(decision?: string) {
    if (state !== 'idle') return
    setState('sending')
    setError('')
    try {
      await api.replyAction(gateway, token, session, turn, action.id, decision ? { decision } : { answers })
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
          <Text selectable style={{ color: c.text }}>{q.question}</Text>
          {!!q.options?.length && <View style={styles.choices}>
            {q.options.map(option => button(option.label, () => save(q.id, option.label), state !== 'idle', answers[q.id] === option.label))}
          </View>}
          {(q.isOther || !q.options?.length) && <TextInput
            value={answers[q.id] ?? ''} onChangeText={text => save(q.id, text)} editable={state === 'idle'}
            accessibilityLabel={q.question} placeholder="输入回答" placeholderTextColor={c.muted}
            maxLength={4096} style={[styles.button, { color: c.text, borderColor: c.border }]}
          />}
        </View>
      ))}
      <View style={styles.choices}>
        {action.kind === 'input'
          ? button('提交回答', () => void submit(), state !== 'idle' || questions.some(q => !answers[q.id]?.trim()))
          : action.decisions?.filter(key => !!labels[key]).map(key => button(labels[key], () => void submit(key)))}
      </View>
      {state !== 'idle' && <Text accessibilityLiveRegion="polite" style={{ color: c.muted }}>
        {state === 'sending' ? '正在提交…' : '已提交，等待 Codex 确认…'}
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
