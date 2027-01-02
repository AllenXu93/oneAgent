import { decompress } from 'zstdify/decompress'
import { sessionCodec, type Checkpoint } from '../../../../shared/session-wire.ts'

import type { ReviewRequest, ScheduleRule, ScheduleRun, ShareOptions, ShareSnapshot } from './workflows'
import { summaryQuery, type SummaryPage } from '../../../../shared/conversation-summary.ts'
import type { StoredTurn } from './turnDetail'
import type { CompletionPage, DeviceRegistration } from './completions'
import type { MessagePart, ResultContent, ResultQuery, TurnResult } from './results'

// The gateway speaks the same JSON the CLI prints. These types mirror the Go
// structs in store and session; only the fields the phone renders are listed.

export interface Ref {
  machine: string
  engine: string
  native_id: string
}

export interface SessionFlags {
  pin?: { value: boolean; at: number }
  follow?: { value: boolean; at: number }
}

export interface Session extends Ref, SessionFlags {
  address: string
  cwd: string
  is_worktree?: boolean
  parent?: string
  parent_thread_id?: string
  agent_path?: string
  project_id?: string
  project_name?: string
  project_path?: string
  workspace?: string
  workspace_id?: string
  workspace_override?: string
  title?: string
  custom_title?: string
  original_title?: string
  started_at?: string
  updated_at: string
  model?: string
  effort?: string
  managed_id?: string
  conversation_id?: string
  state?: string
  status: string
  incomplete_reason?: string
  owner?: string
  archived?: boolean
  labels?: Record<string, string>
  /** When another device last read this session, when the gateway shares marks. */
  read_at?: string
}

export interface Usage {
  model?: string
  input?: number
  output?: number
  cache_read?: number
  cache_write?: number
}

// TranscriptView is how much of a conversation to read. The default joins each
// tool call with its result, so the work is visible without the payloads;
// "chat" is only what was said and "full" adds thinking and tool input/output.
export type TranscriptView = 'default' | 'chat' | 'full'

export interface SessionWatch {
  session: string
  turn?: string
  status: string
  error?: string
}

export interface PromptDisplay {
  watch?: SessionWatch
  text: string
  parts?: MessagePart[]
  files?: string[]
}

export interface TranscriptEvent {
  user_display?: PromptDisplay
  ts: string
  turn?: number
  turn_id?: string
  turn_order?: number
  turn_started_at?: string
  position?: number
  message_id?: string
  stream_id?: string
  type: string
  text?: string
  parts?: MessagePart[]
  tool?: string
  call_id?: string
  input?: unknown
  output?: string
  output_bytes?: number
  is_error?: boolean
  error_kind?: string
  summary?: string
  kind?: string
  command?: string
  path?: string
  pattern?: string
  old_text?: string
  new_text?: string
  imported?: boolean
  usage?: Usage
  /** A message typed here that the transcript has not received yet. */
  pending?: boolean
}

// Only stream windows carry a server-issued resume checkpoint.
export type StreamWindow = Transcript & { checkpoint?: Checkpoint }

export interface Transcript {
  session: string
  status: string
  turn_id?: string
  events: TranscriptEvent[]
  next_cursor: number
  previous_cursor?: number
  result_summaries?: import("./results").TurnResultUpdate[]
  pending?: TranscriptEvent[]
}

export interface MessageHit {
  id: string
  session: Session
  role: 'user' | 'assistant'
  ts: string
  before: string
  match: string
  after: string
}

export interface SessionList {
  sessions: Session[]
  total: number
}

/** SessionFile is one read-only preview from a session's working directory. */
export interface SessionFile {
  path: string
  kind: 'text' | 'image'
  content?: string
  /** Base64 bytes for an image. */
  data?: string
  mime?: string
  size: number
  truncated?: boolean
}

// WorkspaceMember is one machine's registration under a server workspace. The
// key is what the machine's sessions carry as workspace_id, so a phone can
// group the same repository on two machines as one row.
export interface WorkspaceMember {
  machine?: string
  key: string
  name?: string
  path?: string
  paths?: string[]
}

export interface WorkspaceGroup {
  id: string
  name: string
  repo?: string
  members: WorkspaceMember[]
}

// ModelInfo and Catalog mirror engine.Model and engine.Catalog in the Go
// gateway; the phone only needs what a picker shows.
export interface ModelInfo {
  id: string
  name?: string
  efforts?: string[]
  reasoning?: string
  fast?: boolean
  images?: boolean
}

export interface Catalog {
  models: ModelInfo[]
  default?: string
  source: string
}

export interface CLICapabilities {
  efforts?: string[]
  model_switch?: boolean
  /** native joins the running turn; queued/none run the message next. */
  steer?: 'native' | 'queued' | 'none'
  steer_images?: boolean
}

export interface MachineCLI {
  cli: string
  name?: string
  installed: boolean
  version?: string
  capabilities?: CLICapabilities
}

export interface DirectoryPage {
  path: string
  parent: string
  entries: string[]
  next?: string
}

export interface MachineInfo {
  workspaces?: WorkspaceMember[]
  clis?: MachineCLI[]
  models?: Record<string, Catalog>
  updated_at?: string
}

// MachineStatus is one machine the gateway has heard from.
export interface MachineStatus {
  machine: string
  last_seen: string
  online?: boolean
}

// The gateway groups calls by hour, workspace, engine, machine and price tier.
export interface UsageRow {
  time: string
  project?: string
  machine?: string
  engine?: string
  model: string
  calls: number
  input: number
  output: number
  cache_read: number
  cache_write: number
  long_context?: boolean
  /** Gateway estimate in USD; absent from gateways that only report tokens. */
  cost_usd?: number
  priced?: boolean
}

export interface CostModel {
  model: string
  calls: number
  input: number
  output: number
  cache_read: number
  cache_write: number
  cost_usd: number
  priced: boolean
}

/** SessionCost is priced by the gateway, so the phone needs no rate table. */
export interface SessionCost {
  cost_usd: number
  calls: number
  input: number
  output: number
  cache_read: number
  cache_write: number
  /** Cache reads over every prompt token, 0 when there were none. */
  cache_hit: number
  unpriced?: string[]
  models: CostModel[]
}

// RunResult is what a cross-machine create leaves behind: the session the
// machine started, already named the way every other route names it.
export interface RunResult {
  id?: string
  engine?: string
  native_id?: string
  cwd?: string
  title?: string
  status?: string
}

export interface SendOptions {
  queue?: boolean
  model?: string
  effort?: string
  service_tier?: 'default' | 'priority'
  attachment_ids?: string[]
  request_id?: string
}

// SendResult says how the machine accepted a message: started, queued behind
// the running turn, or steered into it. A queued message carries the turn ID
// that steer/remove act on.
export interface SendResult {
  id?: string
  mode?: string
  turn_id?: string
}

export interface QueueEntry {
  has_images?: boolean
  turn_id: string
  text: string
  steerable: boolean
  separate_turn?: boolean
}

export interface SendReceipt<T = SendResult> {
  state: 'accepted' | 'rejected' | 'pending' | 'unknown'
  result?: T
  failure?: string
}

export interface NewSession {
  interactive?: boolean
  machine: string
  engine: string
  cwd?: string
  workspace?: string
  prompt: string
  model?: string
  effort?: string
  service_tier?: 'default' | 'priority'
  attachment_ids?: string[]
  request_id?: string
}

export class ApiError extends Error {
  readonly status: number

  constructor(message: string, status: number) {
    super(message)
    this.status = status
  }
}

export function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error)
}

export function refOf(ref: Ref): string {
  return `${ref.machine}:${ref.engine}:${ref.native_id}`
}

function query(params: Record<string, string | number | boolean | undefined>): string {
  const parts: string[] = []
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === '' || value === false) continue
    parts.push(`${encodeURIComponent(key)}=${encodeURIComponent(String(value))}`)
  }
  return parts.length ? '?' + parts.join('&') : ''
}

export const codec = sessionCodec(decompress)

async function request<T>(
  gateway: string,
  token: string,
  path: string,
  init?: RequestInit,
  timeoutMs = 20_000,
): Promise<T> {
  const headers = new Headers(init?.headers)
  headers.set('Authorization', `Bearer ${token}`)
  headers.set('Accept', codec.accept(path, init?.method))
  if (init?.body != null) headers.set('Content-Type', 'application/json')

  const controller = new AbortController()
  const abort = () => controller.abort()
  init?.signal?.addEventListener('abort', abort, { once: true })
  if (init?.signal?.aborted) abort()
  const timer = setTimeout(() => controller.abort(), timeoutMs)
  let response: Response
  let text: string
  try {
    response = await fetch(gateway.replace(/\/+$/, '') + path, {
      ...init,
      headers,
      signal: controller.signal,
    })
    text = await codec.text(response)
  } catch {
    throw new ApiError(
      controller.signal.aborted ? '网关响应超时，请稍后再试' : '连不上网关，检查网络和证书信任',
      0,
    )
  } finally {
    clearTimeout(timer)
    init?.signal?.removeEventListener('abort', abort)
  }

  let body: unknown = null
  if (text) {
    try {
      body = JSON.parse(text)
    } catch {
      body = text
    }
  }
  if (!response.ok) {
    const message =
      typeof body === 'object' && body !== null && 'error' in body && typeof body.error === 'string'
        ? body.error
        : `请求失败 (${response.status})`
    throw new ApiError(message, response.status)
  }
  return body as T
}

const sessionPath = (ref: Ref) => `/v1/sessions/${encodeURIComponent(refOf(ref))}`

export interface AssistantSettings {
  enabled: boolean
  name: string
  url: string
  model: string
  key_set: boolean
}

type AssistantProfile = {file: 'agent.md' | 'memory.md'; body: string; version: string}

export type AssistantHost = { id: string; machine: string; ready?: boolean; model?: string }
export type AssistantDirectory = { path: string; parent: string; entries: string[]; next?: string }
export interface AssistantRequest {
  host_id?: string
  cwd?: string
  cursor?: string
  profile?: Partial<AssistantProfile>
  scope?: string
  avatar?: number
  after?: number
  op: 'hosts' | 'directories' | 'notifications' | 'list' | 'open' | 'create' | 'send' | 'rename' | 'archive' | 'restore' | 'settings' | 'save' | 'profile' | 'save_profile'
  thread_id?: string
  id?: string
  before?: number
  text?: string
  config?: AssistantSettings & { api_key: string }
}

interface AssistantOverviewGroup { count: number; items: AssistantOverviewItem[] }
export interface AssistantOverviewItem {
  detail?: string
  checked?: number
  failed?: boolean
  id: string
  label: string
  state: string
  due?: number
}

export interface AssistantSnapshot {
  hosts?: AssistantHost[]
  host?: AssistantHost
  directory?: AssistantDirectory
  legacy?: boolean
  alerts?: { scope: string; next: number; items: { id: number; thread: string; kind: string; title: string }[] }
  profile?: AssistantProfile
  overview?: Record<'tasks' | 'todos' | 'watches' | 'alarms', AssistantOverviewGroup> & { runs?: AssistantOverviewGroup; memories?: AssistantOverviewGroup }
  enabled: boolean
  name: string
  settings?: AssistantSettings
  threads: {
    id: string; cwd?: string; all_sessions?: boolean; avatar?: number; title: string; updated: number; archived: boolean; pending: boolean
    active_runs?: number; waiting_runs?: number
    preview?: string; attention?: number; todo_count?: number; watch_count?: number; next_alarm?: number
  }[]
  thread_id: string
  messages: {
    id: string; seq: number; at: number; text: string; reply: string; pending: boolean
    kind?: 'user' | 'agent' | 'watch' | 'timer' | 'goal'
    status?: 'queued' | 'running' | 'completed' | 'failed'
    stage?: string; ahead?: number
    reading?: string
    operations?: { label: string; status: string; detail?: string }[]
    sources?: { ref: string; title?: string }[]
  }[]
  more: boolean
}

export const api = {
  assistant(gateway: string, token: string, input: AssistantRequest) {
    return request<AssistantSnapshot>(gateway, token, input.host_id || input.op === 'hosts' ? '/v1/assistant/hosts' : '/v1/assistant',
      { method: 'POST', body: JSON.stringify(input), redirect: 'error' }, 10_000)
  },

  schedules(gateway: string, token: string) {
    return request<ScheduleRule[]>(gateway, token, '/v1/schedules')
  },
  createSchedule(gateway: string, token: string, rule: Omit<ScheduleRule, 'id' | 'paused' | 'next_at'>) {
    return request<ScheduleRule>(gateway, token, '/v1/schedules', { method: 'POST', body: JSON.stringify(rule) })
  },
  changeSchedule(gateway: string, token: string, id: string, action: 'pause' | 'resume' | 'delete') {
    const path = '/v1/schedules/' + encodeURIComponent(id)
    return request<ScheduleRule | null>(gateway, token, path, action === 'delete'
      ? { method: 'DELETE' } : { method: 'PATCH', body: JSON.stringify({ action }) })
  },
  scheduleRuns(gateway: string, token: string, id: string) {
    return request<ScheduleRun[]>(gateway, token, '/v1/schedules/' + encodeURIComponent(id) + '/runs')
  },
  shareTurn(gateway: string, token: string, ref: Ref, turn: string, options: ShareOptions) {
    return request<ShareSnapshot>(gateway, token, sessionPath(ref) + '/turns/' + encodeURIComponent(turn) + '/share',
      { method: 'POST', body: JSON.stringify(options) }, 90_000)
  },
  shares(gateway: string, token: string, ref: Ref) {
    return request<ShareSnapshot[]>(gateway, token, sessionPath(ref) + '/shares')
  },
  revokeShare(gateway: string, token: string, ref: Ref, id: string) {
    return request<null>(gateway, token, sessionPath(ref) + '/shares/' + encodeURIComponent(id), { method: 'DELETE' })
  },
  pullRequest<T>(gateway: string, token: string, ref: Ref, query: ReviewRequest) {
    return request<{ repository: string; result: T }>(gateway, token, sessionPath(ref) + '/pull-requests',
      { method: 'POST', body: JSON.stringify(query) }, 75_000)
  },
  replyAction(gateway: string, token: string, ref: Ref, turn: string, action: string, answer: { decision?: string; answers?: Record<string, string>; choices?: Record<string, string[]> }) {
    return request<void>(gateway, token, sessionPath(ref) + `/turns/${encodeURIComponent(turn)}/actions/${encodeURIComponent(action)}`, {
      method: 'POST', body: JSON.stringify(answer),
    })
  },

  completions(gateway: string, token: string, after: number | undefined, limit: number) {
    return request<CompletionPage>(gateway, token, '/v1/notifications/completions' + query({ after, limit }))
  },

  device(gateway: string, token: string, method: 'POST' | 'DELETE', device: DeviceRegistration) {
    return request<void>(gateway, token, '/v1/notifications/devices', { method, body: JSON.stringify(device) })
  },

  list(gateway: string, token: string, limit = 200, signal?: AbortSignal): Promise<SessionList> {
    return request<SessionList>(gateway, token, '/v1/sessions' + query({ limit }), { signal })
  },

  recentRuns(gateway: string, token: string, machine: string, engine: string, signal: AbortSignal) {
    return request<SessionList>(gateway, token, '/v1/sessions' + query({ machine, engine, managed: true, limit: 50 }), { signal })
  },

  async searchSessions(gateway: string, token: string, options: {
    q: string; machine?: string; engine?: string; active?: boolean; after?: string; messages?: boolean
  }, signal: AbortSignal): Promise<{ sessions: Session[]; next_cursor: string; hits?: MessageHit[] }> {
    const { messages, ...params } = options
    if (!messages) {
      return request<SessionList & { next_cursor: string }>(gateway, token,
        '/v1/sessions/search' + query(params), { signal })
    }
    const page = await request<{ hits: MessageHit[]; next_cursor: string }>(gateway, token,
      '/v1/messages/search', { method: 'POST', body: JSON.stringify(params), signal })
    if (!Array.isArray(page?.hits)) throw new ApiError('网关不支持消息内容搜索', 501)
    return { ...page, sessions: page.hits.map(hit => hit.session) }
  },

  workspaces(gateway: string, token: string, signal?: AbortSignal): Promise<WorkspaceGroup[]> {
    return request<WorkspaceGroup[]>(gateway, token, '/v1/workspaces', { signal })
  },

  rename(gateway: string, token: string, ref: Ref, title: string) {
    return request<{ result: { title: string } }>(gateway, token, sessionPath(ref) + '/rename', {
      method: 'POST', body: JSON.stringify({ title }),
    })
  },

  get(gateway: string, token: string, ref: Ref, signal?: AbortSignal): Promise<Session> {
    return request<Session>(gateway, token, sessionPath(ref), { signal })
  },

  resolveSession(gateway: string, token: string, ref: Ref, target: string, watch: boolean, signal: AbortSignal) {
    const params = watch ? { watch: target } : { link: target }
    return request<Session>(gateway, token, sessionPath(ref) + '/resolve' + query(params), { signal })
  },

  agents(gateway: string, token: string, ref: Ref): Promise<Session[]> {
    return request<Session[]>(gateway, token, sessionPath(ref) + '/agents')
  },

  sessionCost(gateway: string, token: string, ref: Ref, signal?: AbortSignal): Promise<SessionCost> {
    return request<SessionCost>(gateway, token, sessionPath(ref) + '/cost', { signal })
  },

  /** file reads one path under the session's working directory, on its machine. */
  file(gateway: string, token: string, ref: Ref, path: string): Promise<SessionFile> {
    return request<SessionFile>(
      gateway,
      token,
      sessionPath(ref) + '/file' + query({ path }),
      undefined,
      40_000,
    )
  },

  setSessionFlags(gateway: string, token: string, changes: Record<string, SessionFlags>) {
    return request<{ ok: boolean }>(gateway, token, '/v1/sessions/flags', {
      method: 'POST', body: JSON.stringify(changes),
    }, 10_000)
  },

  /** markRead shares the phone's read mark so other devices drop the dot. */
  markRead(gateway: string, token: string, ref: Ref, at?: string): Promise<{ read_at: string }> {
    return request<{ read_at: string }>(gateway, token, sessionPath(ref) + '/read', {
      method: 'POST',
      body: JSON.stringify(at ? { at } : {}),
    }, 10_000)
  },

  summary(gateway: string, token: string, ref: Ref, before: number, signal: AbortSignal) {
    return request<SummaryPage & { result_summaries?: import('./results').TurnResultUpdate[] }>(
      gateway, token, sessionPath(ref) + '/events?' + summaryQuery(before), { signal },
    )
  },

  async turn(gateway: string, token: string, ref: Ref, key: string, signal: AbortSignal) {
    const page = await request<{ turn?: StoredTurn }>(
      gateway, token, sessionPath(ref) + '/events' + query({ view: 'turn', turn_key: key }), { signal },
    )
    if (!page.turn || page.turn.key !== key) throw new Error('未找到这一轮对话')
    return page.turn
  },

  events(
    gateway: string,
    token: string,
    ref: Ref,
    view: TranscriptView = 'default',
    tail = 200,
    window?: { before?: number | string },
    signal?: AbortSignal,
  ): Promise<Transcript> {
    return request<Transcript>(
      gateway,
      token,
      sessionPath(ref) + '/events' + query({ view: view === 'default' ? '' : view, tail, window: !!window || undefined, before: window?.before }),
      { signal },
    )
  },

  turnResult(gateway: string, token: string, ref: Ref, turnID: string, input: ResultQuery = {}, signal?: AbortSignal) {
    return request<TurnResult>(gateway, token, sessionPath(ref) + `/turns/${encodeURIComponent(turnID)}/result`, {
      method: 'POST', body: JSON.stringify(input), signal,
    }, 40_000)
  },

  attachment(gateway: string, token: string, ref: Ref, id: string, thumbnail: boolean, signal?: AbortSignal, turnID?: string) {
    const validTurn = turnID && /^[A-Za-z0-9_-]{16,80}$/.test(turnID) ? turnID : undefined
    return request<ResultContent>(gateway, token, sessionPath(ref) + `/attachments/${encodeURIComponent(id)}` + query({ thumbnail, turn_id: validTurn }), { signal }, 40_000)
  },

  uploadImage(gateway: string, token: string, machine: string, mime: string, data: string) {
    return request<{ id: string }>(gateway, token, '/v1/attachments', {
      method: 'POST', body: JSON.stringify({ machine, mime, data }),
    }, 60_000)
  },

  send(
    gateway: string,
    token: string,
    ref: Ref,
    text: string,
    options: SendOptions = {},
  ): Promise<{ result: SendResult }> {
    return request<{ result: SendResult }>(
      gateway,
      token,
      sessionPath(ref) + '/messages',
      {
        method: 'POST',
        body: JSON.stringify({
          text,
          queue: options.queue ?? false,
          ...(options.model ? { model: options.model } : {}),
          ...(options.effort ? { effort: options.effort } : {}),
          ...(options.service_tier ? { service_tier: options.service_tier } : {}),
          ...(options.attachment_ids?.length ? { attachment_ids: options.attachment_ids } : {}),
          ...(options.request_id ? { request_id: options.request_id } : {}),
        }),
      },
      40_000,
    )
  },

  sendReceipt(gateway: string, token: string, ref: Ref, requestID: string): Promise<SendReceipt> {
    return request<SendReceipt>(gateway, token, sessionPath(ref) + '/messages/' + encodeURIComponent(requestID), undefined, 5_000)
  },

  createReceipt(gateway: string, token: string, machine: string, engine: string, requestID: string): Promise<SendReceipt<RunResult>> {
    const path = '/v1/machines/' + encodeURIComponent(machine) + '/runs/' + encodeURIComponent(requestID)
    return request(gateway, token, path + query({ engine }), undefined, 5_000)
  },

  async queue(gateway: string, token: string, ref: Ref, signal?: AbortSignal) {
    const { result } = await request<{ result: QueueEntry[] | { items: QueueEntry[]; approval?: string; approval_options?: string[]; active_turn?: string } }>(
      gateway, token, sessionPath(ref) + '/queue?controls=1', { signal })
    // Older gateways return only the queue.
    const reply = Array.isArray(result) ? { result, approval: undefined, activeTurn: undefined }
      : { result: result?.items, approval: result?.approval, activeTurn: result?.active_turn }
    if (!Array.isArray(reply?.result) || reply.result.some(row =>
      typeof row?.turn_id !== 'string' || !row.turn_id || typeof row.text !== 'string' ||
      typeof row.steerable !== 'boolean' || (row.separate_turn != null && typeof row.separate_turn !== 'boolean')
    )) throw new Error('排队列表格式无效')
    const options = !Array.isArray(result) && Array.isArray(result.approval_options) && result.approval !== 'no-tools'
      ? result.approval_options.filter(mode => mode === 'interactive' || mode === 'default') : []
    return { ...reply, ...(options.length ? { approvalOptions: options } : {}) }
  },

  async setApproval(gateway: string, token: string, ref: Ref, managedID: string, expected: string, mode: 'interactive' | 'default') {
    const { result } = await request<{ result: string }>(gateway, token, sessionPath(ref) + '/approval', {
      method: 'POST',
      body: JSON.stringify({ managed_id: managedID, expected, mode }),
    })
    if (result !== mode && !(mode === 'default' && result === 'native')) throw new Error('权限未同步，请刷新后重试')
    return result
  },

  steer(gateway: string, token: string, ref: Ref, turnID: string): Promise<{ result: SendResult }> {
    return request<{ result: SendResult }>(gateway, token, sessionPath(ref) + '/steer', {
      method: 'POST',
      body: JSON.stringify({ turn_id: turnID }),
    })
  },

  removeQueued(gateway: string, token: string, ref: Ref, turnID: string): Promise<{ result: unknown }> {
    return request<{ result: unknown }>(gateway, token, sessionPath(ref) + '/remove', {
      method: 'POST',
      body: JSON.stringify({ turn_id: turnID }),
    })
  },

  machines(gateway: string, token: string, signal?: AbortSignal): Promise<MachineStatus[]> {
    return request<MachineStatus[]>(gateway, token, '/v1/machines', { signal })
  },

  usage(gateway: string, token: string, from: Date, to = new Date(), signal?: AbortSignal): Promise<UsageRow[]> {
    return request<UsageRow[]>(
      gateway,
      token,
      '/v1/usage' + query({ from: from.toISOString(), to: to.toISOString() }),
      { signal },
    )
  },

  machine(gateway: string, token: string, machine: string, signal?: AbortSignal): Promise<MachineInfo> {
    return request<MachineInfo>(
      gateway,
      token,
      `/v1/machines/${encodeURIComponent(machine)}`,
      { signal },
    )
  },

  browseDirectories(gateway: string, token: string, machine: string, path: string, after: string, signal: AbortSignal) {
    return request<DirectoryPage>(gateway, token, '/v1/machines/' + encodeURIComponent(machine) + '/directories', {
      method: 'POST', body: JSON.stringify({ path, after }), signal,
    })
  },

  create(gateway: string, token: string, input: NewSession): Promise<{ result: RunResult }> {
    const { interactive, ...body } = input
    return request<{ result: RunResult }>(
      gateway,
      token,
      interactive ? '/v1/sessions/interactive' : '/v1/sessions',
      { method: 'POST', body: JSON.stringify(body) },
      40_000,
    )
  },

  archive(gateway: string, token: string, ref: Ref, archived: boolean): Promise<{ result: unknown }> {
    return request<{ result: unknown }>(gateway, token, sessionPath(ref) + '/archive', {
      method: 'POST',
      body: JSON.stringify({ archived }),
    })
  },

  cancel(gateway: string, token: string, ref: Ref, turnID: string): Promise<{ result: unknown }> {
    return request<{ result: unknown }>(gateway, token, sessionPath(ref) + '/cancel', {
      method: 'POST',
      body: JSON.stringify({ turn_id: turnID }),
    })
  },

  stop(gateway: string, token: string, ref: Ref): Promise<{ result: unknown }> {
    return request<{ result: unknown }>(gateway, token, sessionPath(ref) + '/stop', {
      method: 'POST',
      body: '{}',
    })
  },
}
