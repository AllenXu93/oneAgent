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

export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
  ) {
    super(message)
  }
}

export function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error)
}

export function refOf(ref: Ref): string {
  return `${ref.machine}:${ref.engine}:${ref.native_id}`
}

async function request<T>(token: string, path: string, init?: RequestInit): Promise<T> {
  const headers = new Headers(init?.headers)
  headers.set('Authorization', `Bearer ${token}`)
  if (init?.body != null) headers.set('Content-Type', 'application/json')

  let response: Response
  try {
    response = await fetch(path, { ...init, headers })
  } catch {
    throw new ApiError('连不上网关，检查网络或 Tailscale', 0)
  }

  const text = await response.text()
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
  list(token: string, limit = 100): Promise<SessionList> {
    return request<SessionList>(token, `/v1/sessions?limit=${limit}`)
  },

  events(token: string, ref: Ref, view: string, tail = 200): Promise<Transcript> {
    const params = new URLSearchParams()
    if (view) params.set('view', view)
    params.set('tail', String(tail))
    return request<Transcript>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}/events?${params}`)
  },

  send(token: string, ref: Ref, text: string, queue: boolean): Promise<{ result: unknown }> {
    return request<{ result: unknown }>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}/messages`, {
      method: 'POST',
      body: JSON.stringify({ text, queue }),
    })
  },

  archive(token: string, ref: Ref, archived: boolean): Promise<{ result: unknown }> {
    return request<{ result: unknown }>(token, `/v1/sessions/${encodeURIComponent(refOf(ref))}/archive`, {
      method: 'POST',
      body: JSON.stringify({ archived }),
    })
  },
}
