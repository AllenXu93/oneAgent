import type { Session, SessionCost } from './api'

// Session rows and the detail header use the same status mapping.
export type Tone = 'run' | 'wait' | 'fail' | 'ok' | 'idle'

export function title(session: Session): string {
  const name = session.title?.trim()
  if (name) return name
  const dir = session.cwd?.split('/').filter(Boolean).pop()
  if (dir) return dir
  return `${session.engine} · ${session.native_id.slice(0, 8)}`
}

export function cleanDir(path?: string): string {
  return (path?.trim() ?? '').replace(/\\/g, '/').replace(/\/+$/, '')
}

// Keep the project and the most specific directory visible in a single line.
// A linked checkout belongs to the project, regardless of its physical path.
export function sessionLocation(session: Session, workspaceName?: string): string {
  const project = cleanDir(session.project_path)
  const registered = workspaceName === session.workspace_id?.trim() ? undefined : workspaceName
  const workspace = session.workspace_override === 'none' ? '' : registered?.trim() || session.workspace?.trim()
  const name = session.project_name?.trim() || project.split('/').pop() || workspace
  if (session.is_worktree) return name || '未归组'

  const cwd = cleanDir(session.cwd)
  if (!cwd) return name || (session.cwd?.trim() === '/' ? '/' : '')
  if (!name) {
    const local = cwd.replace(/^(?:\/(?:Users|home)|[A-Za-z]:\/Users)\/[^/]+(?=\/|$)/, '~')
    return local.split('/').filter(Boolean).slice(-2).join('/')
  }
  const parts = cwd.split('/')
  const root = project ? project.split('/').length - 1 : parts.lastIndexOf(name)
  if (root < 0 || (project && !cwd.startsWith(project + '/'))) return name
  const relative = parts.slice(root + 1)
  if (!relative.length) return name
  return name + '/' + (relative.length > 2 ? '…/' + relative.at(-1) : relative.join('/'))
}

const runningStatuses = new Set(['running', 'in_progress', 'working', 'starting', 'active'])

export function isRunningStatus(status: string): boolean {
  return runningStatuses.has(status)
}

// tokenCount keeps a usage figure readable: exact below a thousand, then k and
// M with one decimal.
export function tokenCount(n?: number): string {
  const value = n ?? 0
  if (value < 1_000) return `${value}`
  if (value < 1_000_000) return `${(value / 1_000).toFixed(1)}k`
  return `${(value / 1_000_000).toFixed(1)}M`
}

// money keeps an estimate honest: cents for ordinary spend, four digits for a
// fraction of a cent, and a dash when the gateway could not price the model.
export function money(usd?: number, priced = true): string {
  if (!priced) return '未定价'
  const value = usd ?? 0
  if (!Number.isFinite(value) || value <= 0) return '$0'
  if (value < 0.01) return `$${value.toFixed(4)}`
  if (value < 100) return `$${value.toFixed(2)}`
  return `$${Math.round(value)}`
}

export function sessionPrice(cost: SessionCost) {
  if (!cost.unpriced?.length) return money(cost.cost_usd)
  if (!cost.cost_usd && !cost.models?.some(model => model.priced)) return '未定价'
  return '≥ ' + money(cost.cost_usd)
}

export function cacheHit(ratio?: number): string {
  if (ratio == null || !Number.isFinite(ratio) || ratio < 0) return '—'
  if (ratio === 0) return '0%'
  const value = ratio
  return `${(value * 100).toFixed(value >= 0.1 ? 0 : 1)}%`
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
export type Window = 'all' | '1h' | '3h' | '1d' | '1w' | '1m'

export const windows: { value: Window; label: string }[] = [
  { value: 'all', label: '不限时间' },
  { value: '1h', label: '1 小时' },
  { value: '3h', label: '3 小时' },
  { value: '1d', label: '1 天' },
  { value: '1w', label: '1 周' },
  { value: '1m', label: '1 个月' },
]

export function windowLabel(value: Window): string {
  return windows.find((item) => item.value === value)?.label ?? '不限时间'
}

export function inActivityWindow(session: Session, cutoff: number, keepPins: boolean) {
  if (!cutoff || (keepPins && session.pin?.value)) return true
  return Date.parse(session.updated_at.replace(/(\.\d{3})\d+/, '$1')) >= cutoff
}

export function windowCutoff(value: Window, now: number): number {
  const at = new Date(now)
  switch (value) {
    case 'all':
      return 0
    case '1h':
      return now - 3_600_000
    case '3h':
      return now - 3 * 3_600_000
    case '1w':
      at.setDate(at.getDate() - 7)
      return at.getTime()
    case '1m': {
      const day = at.getDate()
      at.setDate(0)
      at.setDate(Math.min(day, at.getDate()))
      return at.getTime()
    }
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

// statusLabel says how a session ended. "incomplete" alone is too vague, so
// the reason names the way it stopped; 未完成 is only the fallback.
export function interactionLabel(session: StatusLike): string | undefined {
  if (!isRunningStatus(session.status)) return
  if (session.incomplete_reason === 'approval_required') return '待审批'
  if (session.incomplete_reason === 'input_required') return '待回答'
}

export function statusLabel(session: { status: string; incomplete_reason?: string }): string {
  if (isRunningStatus(session.status)) return interactionLabel(session) ?? '运行中'
  switch (session.status) {
    case 'waiting':
      return '待回答'
    case 'blocked':
      return '受阻'
    case 'interrupted':
      return '已中断'
    case 'held':
      return '收尾中'
    case 'incomplete':
      switch (session.incomplete_reason) {
        case 'input_required':
          return '等回答'
        case 'timeout':
          return '已超时'
        case 'busy':
          return '未启动'
        case 'interrupted':
          return '已中断'
        default:
          return '未完成'
      }
    case 'failed':
    case 'error':
      return '失败'
    case 'cancelled':
    case 'stopped':
      return '已取消'
    case 'completed':
    case 'done':
    case 'idle':
      return '已完成'
    case 'archived':
      return '已归档'
    default:
      return session.status || '未知'
  }
}

// abandonedAfter is how long an unfinished conversation stays worth a mark.
// A collected session's file says "open" until its CLI writes a closing word;
// a terminal closed days ago never writes one, and the row would otherwise
// wear an attention dot forever.
const abandonedAfter = 86_400_000

type StatusLike = { status: string; incomplete_reason?: string; updated_at?: string }

function abandoned(session: StatusLike): boolean {
  if (session.status !== 'incomplete' || session.incomplete_reason === 'input_required') {
    return false
  }
  // Some gateways send nanoseconds; keep the three digits Date.parse accepts
  // everywhere, Hermes included.
  const at = Date.parse((session.updated_at ?? '').replace(/(\.\d{3})\d+/, '$1'))
  return Number.isFinite(at) && Date.now() - at > abandonedAfter
}

export function statusTone(session: StatusLike): Tone {
  if (isRunningStatus(session.status)) return interactionLabel(session) ? 'wait' : 'run'
  switch (session.status) {
    case 'held':
    case 'waiting':
    case 'blocked':
    case 'interrupted':
      return 'wait'
    case 'incomplete':
      return abandoned(session) ? 'idle' : 'wait'
    case 'failed':
    case 'error':
      return 'fail'
    case 'completed':
    case 'done':
    case 'idle':
      return 'ok'
    default:
      return 'idle'
  }
}

// isLive marks the sessions worth putting above the rest: a turn is running,
// or the agent stopped to ask something.
export function isLive(session: { status: string; incomplete_reason?: string }): boolean {
  return isRunningStatus(session.status) || session.status === 'held' || needsAnswer(session)
}

export const listStatuses = ['仅活跃', '运行中', '待处理', '待审批', '待回答', '已结束', '已完成', '失败'] as const
export type ListStatus = typeof listStatuses[number]

/** The list filters use the same status groups as the desktop. */
export function listStatus(session: StatusLike, now: number): '运行中' | '待处理' | '已结束' | undefined {
  const { status, incomplete_reason: reason, updated_at } = session
  if (needsAnswer(session)) return '待处理'
  if (isRunningStatus(status)) return '运行中'
  const age = now - Date.parse((updated_at ?? '').replace(/(\.\d{3})\d+/, '$1'))
  if (['completed', 'done', 'idle', 'cancelled', 'stopped', 'archived'].includes(status) ||
      (status === 'incomplete' && reason !== 'input_required' && age > abandonedAfter)) return '已结束'
  if (status && (reason === 'input_required' || age <= 2 * abandonedAfter)) return '待处理'
  return undefined
}

export function needsAnswer(session: StatusLike): boolean {
  return !!interactionLabel(session) || session.status === 'waiting' || (session.status === 'incomplete' && session.incomplete_reason === 'input_required')
}

export function listStatusMatches(session: StatusLike, choice: ListStatus, now: number): boolean {
  switch (choice) {
    case '仅活跃':
      return isLive(session)
    case '待审批':
      return interactionLabel(session) === '待审批'
    case '待回答':
      return needsAnswer(session) && interactionLabel(session) !== '待审批'
    case '已完成':
    case '失败':
      return statusLabel(session) === choice
    default:
      return listStatus(session, now) === choice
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
