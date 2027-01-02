import { summaryQuery, type SummaryPage } from '../../../../shared/conversation-summary.ts'
import { decompress } from 'zstdify/decompress'
import { sessionCodec, type Checkpoint } from '../../../../shared/session-wire.ts'

// The gateway speaks the same JSON the CLI prints. These types mirror the Go
// structs in store and engine; only the fields the phone renders are listed.

export interface Ref {
  machine: string
  engine: string
  native_id: string
}

export interface Session extends Ref {
  address: string
  cwd: string
  parent?: string
  parent_thread_id?: string
  agent_path?: string
  project_id?: string
  project_name?: string
  project_path?: string
  workspace?: string
  title?: string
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
}

export interface Usage {
  model?: string
  input?: number
  output?: number
  cache_read?: number
  cache_write?: number
}

export interface TranscriptEvent {
  turn_order?: number
  parts?: import('../../../../shared/conversation-summary.ts').Message['parts']
  user_display?: import('../../../../shared/conversation-summary.ts').Message['user_display']
  message_id?: string
  stream_id?: string
  ts: string
  turn?: number
  turn_id?: string
  type: string
  text?: string
  tool?: string
  call_id?: string
  input?: unknown
  output?: string
  output_bytes?: number
  is_error?: boolean
  summary?: string
  kind?: string
  command?: string
  path?: string
  pattern?: string
  old_text?: string
  new_text?: string
  imported?: boolean
  usage?: Usage
}

// Only stream windows carry a server-issued resume checkpoint.
export type StreamWindow = Transcript & { checkpoint?: Checkpoint }

export interface Transcript {
  session: string
  status: string
  turn_id?: string
  events: TranscriptEvent[]
  next_cursor: number
  pending?: TranscriptEvent[]
}

export interface SessionList {
  sessions: Session[]
  total: number
}

export interface SendResult {
  mode?: 'started' | 'queued' | 'steered' | 'done'
  turn_id?: string
}

export interface QueuedMessage {
  turn_id: string
  text: string
  steerable: boolean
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

export const codec = sessionCodec(decompress)

async function request<T>(token: string, path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers)
  headers.set('Authorization', `Bearer ${token}`)
  headers.set('Accept', codec.accept(path, init?.method))
  if (init?.body != null) headers.set('Content-Type', 'application/json')

  let response: Response
  try {
    response = await fetch(path, { ...init, headers })
  } catch {
    throw new ApiError('连不上网关，检查网络或 Tailscale', 0)
  }

  const text = await codec.text(response)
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

export const api = {
  get(token: string, ref: Ref): Promise<Session> {
    return request<Session>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}`)
  },
  list(token: string, limit = 100): Promise<SessionList> {
    return request<SessionList>(token, `/v1/sessions?limit=${limit}`)
  },

  summary(token: string, key: string, before: number, signal: AbortSignal) {
    return request<SummaryPage>(token, '/v1/sessions/' + encodeURIComponent(key) + '/events?' + summaryQuery(before), { signal })
  },
  turn(token: string, key: string, turn: string, signal: AbortSignal) {
    return request<{ turn: { key: string; blocks: { kind: string; text?: string; tool?: {
      name: string; summary?: string; output?: string; input?: unknown; command?: string
    } }[] } }>(token, '/v1/sessions/' + encodeURIComponent(key) + '/events?view=turn&turn_key=' + encodeURIComponent(turn), { signal })
  },
  thumbnail(token: string, key: string, id: string, signal: AbortSignal) {
    return request<{ mime: string; data: string }>(token, '/v1/sessions/' + encodeURIComponent(key) +
      '/attachments/' + encodeURIComponent(id) + '?thumbnail=true', { signal })
  },

  events(token: string, ref: Ref, view: string, tail = 200): Promise<Transcript> {
    const params = new URLSearchParams()
    if (view) params.set('view', view)
    params.set('tail', String(tail))
    return request<Transcript>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}/events?${params}`)
  },

  send(token: string, ref: Ref, text: string, queue: boolean, options?: { service_tier?: 'default' | 'priority' }): Promise<{ result: SendResult }> {
    return request<{ result: SendResult }>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}/messages`, {
      method: 'POST',
      body: JSON.stringify({
        text,
        queue,
        ...(options?.service_tier ? { service_tier: options.service_tier } : {}),
      }),
    })
  },

  steer(token: string, ref: Ref, turnID: string): Promise<{ result: SendResult }> {
    return request<{ result: SendResult }>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}/steer`, {
      method: 'POST',
      body: JSON.stringify({ turn_id: turnID }),
    })
  },

  queue(token: string, ref: Ref): Promise<{ result: QueuedMessage[] }> {
    return request<{ result: QueuedMessage[] }>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}/queue`)
  },

  archive(token: string, ref: Ref, archived: boolean): Promise<{ result: unknown }> {
    return request<{ result: unknown }>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}/archive`, {
      method: 'POST',
      body: JSON.stringify({ archived }),
    })
  },
}

export interface ReviewRevision {
  branch?: string
  head: string
}
export interface ReviewRequest {
  omit_requirement?: boolean
  machine: string
  engine: string
  instruction: string
  model?: string
  effort?: string
  base?: string
  paths?: string[]
  source_revision?: ReviewRevision
  use_workspace?: boolean
}
export interface ReviewTask extends ReviewRequest {
  current_workspace?: string
  workspace_name?: string
  id: string
  workspace: string
  source: Ref
  source_dir: string
  subdir?: string
  requirement?: string
  tree: string
  child?: { id: string; native_id?: string; cwd: string; status?: string }
}
export interface ReviewScope {
  base: string
  source_revision?: ReviewRevision
  subdir?: string
  paths: string[] | null
  requirement?: string
  known_baseline: boolean
  targets: { machine: string; path?: string }[]
}
export const reviews = {
  scan: (token: string, session: Ref) =>
    request<ReviewScope>(token, `/v1/sessions/${encodeURIComponent(refOf(session))}/handoff?use_workspace=1`),
  catalog: (token: string, machine: string, signal: AbortSignal) =>
    request<{
      clis: { cli: string; installed: boolean; capabilities: { efforts?: string[] } }[]
      models: Record<string, { models?: { id: string; fast?: boolean }[]; default?: string }>
    }>(token, '/v1/machines/' + encodeURIComponent(machine), { signal }),
  publish: (token: string, session: Ref, data: ReviewRequest) =>
    request<ReviewTask>(token, `/v1/sessions/${encodeURIComponent(refOf(session))}/handoff`, { method: 'POST', body: JSON.stringify(data) }),
  start: (token: string, id: string) => request(token, `/v1/handoffs/${id}/start`, { method: 'POST' }),
  watch: (token: string, after: string, signal: AbortSignal) =>
    request<{ revision: string; tasks?: ReviewTask[] }>(token, '/v1/handoffs?after=' + encodeURIComponent(after), { signal }),
}
