export interface ScheduleRule {
  id: string
  name: string
  prompt: string
  machine: string
  session?: string
  workspace?: string
  engine?: string
  repeat: 'once' | 'daily' | 'weekly'
  zone: string
  starts_at: string
  next_at?: string
  paused: boolean
}

export interface ScheduleRun {
  scheduled_at: string
  state: string
  detail?: string
  result?: string
}

export interface ShareOptions {
  title: string
  include_user: boolean
  files: string[]
  hours: number
  preview: boolean
  proof?: string
}

export interface ShareSnapshot {
  id: string
  title: string
  expires_at: string
  path?: string
  proof?: string
  messages?: { role: string; text: string }[]
  files?: { id: string; name: string }[]
}

export type ReviewDecision = 'COMMENT' | 'APPROVE' | 'REQUEST_CHANGES'

export interface ReviewRequest {
  view: 'list' | 'detail' | 'files' | 'reviews' | 'submit'
  number?: number
  page?: number
  head?: string
  event?: ReviewDecision
  body?: string
}

export interface PullRequest {
  number: number
  title: string
  body?: string
  state: string
  draft: boolean
  user?: { login: string }
  head: { ref: string; sha: string }
  base: { ref: string }
  changed_files?: number
}

export interface PullFile {
  filename: string
  status: string
  additions: number
  deletions: number
  patch?: string
}

export interface PullReview {
  id: number
  user?: { login: string }
  state: string
  body?: string
}

export function scheduleStatus(rule: ScheduleRule) {
  return rule.paused ? '已暂停' : rule.next_at ? '待运行' : '已结束'
}

export function scheduleStart(tomorrow = false, now = new Date()) {
  const date = new Date(now)
  if (tomorrow) {
    date.setDate(date.getDate() + 1)
    date.setHours(9, 0)
  } else date.setTime(date.getTime() + 3600000)
  const pad = (value: number) => String(value).padStart(2, '0')
  return [date.getFullYear(), pad(date.getMonth() + 1), pad(date.getDate())].join('-') +
    ' ' + pad(date.getHours()) + ':' + pad(date.getMinutes())
}

export function localScheduleTime(value: string) {
  const match = /^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2})$/.exec(value.trim())
  if (!match) return undefined
  const [year, month, day, hour, minute] = match.slice(1).map(Number)
  const date = new Date(year, month - 1, day, hour, minute)
  if (date.getFullYear() !== year || date.getMonth() !== month - 1 || date.getDate() !== day ||
      date.getHours() !== hour || date.getMinutes() !== minute) return undefined
  return date
}
