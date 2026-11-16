import type { Session } from './api'

export function title(session: Session): string {
  const name = session.title?.trim()
  if (name) return name
  return `${session.engine} · ${session.native_id.slice(0, 8)}`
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
  return new Date(at).toLocaleDateString('zh-CN', { month: 'numeric', day: 'numeric' })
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

export type Tone = 'run' | 'wait' | 'fail' | 'done'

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
  return path
}

export function shortRef(ref: string): string {
  return ref.length > 24 ? ref.slice(0, 10) + '…' + ref.slice(-8) : ref
}
