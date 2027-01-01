import type { AssistantSnapshot, AssistantOverviewItem } from './api'

type Thread = AssistantSnapshot['threads'][number]
type Message = AssistantSnapshot['messages'][number]

export function assistantRunStatus(t: Thread) {
  const labels = []
  if (t.active_runs && t.active_runs > 0) labels.push('分身处理中 ' + t.active_runs)
  if (t.waiting_runs && t.waiting_runs > 0) labels.push('等你回答 ' + t.waiting_runs)
  return labels.join(' · ')
}

export function assistantStage(m: Message) {
  if (m.status === 'queued' && m.ahead && m.ahead > 0) return '排队中 · 前面还有 ' + m.ahead + ' 条'
  return m.stage || m.reply || '正在回复…'
}

export function assistantNotice(m: Message) {
  // Old servers use reserved IDs. Do not display an internal wake-up as user text.
  if (m.kind === 'agent' || m.id.startsWith('agent/')) return '分身回报'
  if (m.kind === 'watch' || m.kind === 'timer' || m.kind === 'goal' || /^(watch|timer):/.test(m.id))
    return m.text || '助理通知'
  return ''
}

// Render legacy watch excerpts as plain text inside the session link.
export function assistantExcerpt(m: Message) {
  if (m.kind !== 'watch' && !m.id.startsWith('watch:')) return ''
  for (const prefix of ['最新回复节选\n\n', '最终答复节选\n\n']) {
    if (m.reply.startsWith(prefix)) return m.reply.slice(prefix.length).trim()
  }
  return ''
}

const overviewGroups = [
  ['tasks', '任务', '列出所有跟进任务'], ['todos', '待办', '列出所有待办'],
  ['watches', '监听', '列出全部监听'], ['alarms', '闹钟', '列出全部提醒'],
  ['memories', '记忆', '列出长期记忆'], ['runs', '分身', '查看分身进展'],
] as const

export function assistantTips(overview: AssistantSnapshot['overview'], showEmpty = false) {
  return overviewGroups.flatMap(([key, label, command]) => {
    if (!overview) return []
    const group = overview[key] ?? { count: 0, items: [] }
    if (!showEmpty && group.count < 1) return []
    return [{ key, label: label + ' ' + group.count, command, count: group.count, items: (group.items ?? []).slice(0, 5) }]
  })
}

const states: Record<string, string> = {
  saved: '已记住', dependent: '等待前置任务', blocked: '待回答', uncertain: '需核对', review: '待验收', running: '进行中',
  queued: '排队中', waiting: '等待跟进', failed: '失败', open: '待办', active: '监听中', once: '单次', recurring: '重复', paused: '已暂停',
}

function localStamp(ms: number) {
  const date = new Date(ms)
  const pad = (n: number) => String(n).padStart(2, '0')
  return pad(date.getMonth() + 1) + '-' + pad(date.getDate()) + ' ' + pad(date.getHours()) + ':' + pad(date.getMinutes())
}

export function assistantItemDetail(item: AssistantOverviewItem) {
  const checked = item.checked && localStamp(item.checked) + (item.failed ? ' 检查失败' : ' 检查正常')
  return [item.detail, checked].filter(Boolean).join(' · ')
}

export function assistantItemStatus(item: AssistantOverviewItem) {
  const state = states[item.state] || item.state
  if (item.state === 'paused' || !item.due || item.due <= 0) return state
  const prefix = item.failed ? '待重试' : item.state === 'recurring' && item.detail ? '下次' : state
  return prefix + '  ' + localStamp(item.due)
}

export function startsBackSwipe(x: number, dx: number, dy: number, touches: number) {
  return touches === 1 && x <= 36 && dx > 9 && dx > Math.abs(dy) * 1.6
}

export function finishesBackSwipe(dx: number, dy: number, vx: number, width: number) {
  return dx > Math.abs(dy) && (dx >= Math.min(width * 0.28, 132) || (dx > 36 && vx > 0.55))
}
