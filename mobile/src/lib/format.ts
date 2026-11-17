import type { Session } from './api'

export type Tone = 'run' | 'wait' | 'fail' | 'done'

export function title(session: Session): string {
  const name = session.title?.trim()
  if (name) return name
  const dir = session.cwd?.split('/').filter(Boolean).pop()
  if (dir) return dir
  return `${session.engine} · ${session.native_id.slice(0, 8)}`
}

// tokenCount keeps a usage figure readable: exact below a thousand, then k and
// M with one decimal.
export function tokenCount(n?: number): string {
  const value = n ?? 0
  if (value < 1_000) return `${value}`
  if (value < 1_000_000) return `${(value / 1_000).toFixed(1)}k`
  return `${(value / 1_000_000).toFixed(1)}M`
}

export function relative(iso?: string): string {
  if (!iso) return ''
  const at = new Date(iso).getTime()
  if (!Number.isFinite(at) || at <= 0) return ''
  const diff = Date.now() - at
  if (diff < 60_000) return '刚刚'
  if (diff < 3_600_000) return `${Math.floor(diff / 60_000)} 分钟前`
  if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)} 小时前`
  if (diff < 7 * 86_400_000) return `${Math.floor(diff / 86_400_000)} 天前`
  // The desktop writes the date the same way, so a row crossing the day
  // boundary does not change shape between the two clients.
  const date = new Date(at)
  return `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())}`
}

function pad(value: number): string {
  return value < 10 ? `0${value}` : String(value)
}

// The activity window is the desktop's filter. "1 个月" goes by the calendar,
// so it means the same date last month rather than thirty days.
export type Window = '1h' | '3h' | '1d' | '1w' | '1m'

export const windows: { value: Window; label: string }[] = [
  { value: '1h', label: '1 小时' },
  { value: '3h', label: '3 小时' },
  { value: '1d', label: '1 天' },
  { value: '1w', label: '1 周' },
  { value: '1m', label: '1 个月' },
]

export function windowLabel(value: Window): string {
  return windows.find((item) => item.value === value)?.label ?? '1 天'
}

export function windowCutoff(value: Window, now: number): number {
  const at = new Date(now)
  switch (value) {
    case '1h':
      return now - 3_600_000
    case '3h':
      return now - 3 * 3_600_000
    case '1w':
      at.setDate(at.getDate() - 7)
      return at.getTime()
    case '1m':
      at.setMonth(at.getMonth() - 1)
      return at.getTime()
    default:
      at.setDate(at.getDate() - 1)
      return at.getTime()
  }
}

export function clock(iso?: string): string {
  if (!iso) return ''
  const at = new Date(iso).getTime()
  if (!Number.isFinite(at) || at <= 0) return ''
  return new Date(at).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' })
}

export function statusLabel(session: { status: string; incomplete_reason?: string }): string {
  switch (session.status) {
    case 'in_progress':
      return '运行中'
    case 'held':
      return '处理中'
    case 'incomplete':
      return session.incomplete_reason === 'input_required' ? '等回答' : '已中断'
    case 'failed':
      return '失败'
    case 'cancelled':
      return '已取消'
    case 'completed':
      return '完成'
    default:
      return session.status || '未知'
  }
}

export function statusTone(session: { status: string; incomplete_reason?: string }): Tone {
  switch (session.status) {
    case 'in_progress':
    case 'held':
      return 'run'
    case 'incomplete':
      return session.incomplete_reason === 'input_required' ? 'wait' : 'done'
    case 'failed':
      return 'fail'
    default:
      return 'done'
  }
}

// isLive marks the sessions worth putting above the rest: a turn is running,
// or the agent stopped to ask something.
export function isLive(session: { status: string; incomplete_reason?: string }): boolean {
  const tone = statusTone(session)
  return tone === 'run' || tone === 'wait'
}

// Tool events of the default view carry ok / failed / pending in Text.
export function toolState(text?: string): string {
  switch (text) {
    case 'ok':
      return '完成'
    case 'failed':
      return '失败'
    case 'pending':
      return '进行中'
    default:
      return text ?? ''
  }
}

export function shortPath(path?: string): string {
  if (!path) return ''
  const home = '/Users/'
  if (path.startsWith(home)) {
    const rest = path.split('/').slice(2).join('/')
    return '~/' + rest
  }
  if (path.startsWith('/home/')) {
    const rest = path.split('/').slice(2).join('/')
    return '~/' + rest
  }
  return path
}

export function lastPath(path?: string): string {
  if (!path) return ''
  const parts = path.split('/').filter(Boolean)
  return parts.length > 2 ? '…/' + parts.slice(-2).join('/') : path
}

// workspaceKey is what makes the same workspace on two machines one group. The
// daemon records the cross-machine ID; an older row only has the name, which is
// the same fallback the daemon uses for a non-git workspace.
export function workspaceKey(session: Session): string {
  const id = session.workspace_id?.trim()
  if (id) return id
  const name = session.workspace?.trim()
  return name ? `name:${name}` : ''
}

export function effortLabel(effort: string): string {
  switch (effort) {
    case 'off':
      return '关闭'
    case 'minimal':
      return '极低'
    case 'low':
      return '低'
    case 'medium':
      return '中'
    case 'high':
      return '高'
    case 'xhigh':
      return '极高'
    case 'max':
      return '最高'
    default:
      return effort
  }
}
