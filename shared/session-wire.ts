// One wire contract for Expo and the browser. The two bundles supply their
// own installed decoder so Metro and Vite can resolve dependencies locally.
export const zstdProtocol = 'oneagent.session.zstd.v1'
export const deltaProtocol = 'oneagent.session.delta.v1'
const mediaType = 'application/vnd.oneagent.session.zstd.v1'
const maxFrame = 16 << 20
// Byte-for-byte copy of pkg/gatewayhttp/session-v1.dict, checked in the wire tests.
const dictionaryText = '{"session":{"machine":"","engine":"codex","native_id":"","address":"","cwd":"","workspace_id":"","title":"","updated_at":"2026-01-01T00:00:00Z","model":"","status":"in_progress"},"events":[{"offset":0,"index":0,"event":{"ts":"2026-01-01T00:00:00Z","turn_id":"","seq":1,"type":"user","text":""}},{"offset":0,"index":0,"event":{"type":"tool_use","tool":"shell","call_id":"","input":{"command":""}}},{"type":"tool_result","output":"","output_bytes":0},{"type":"assistant","text":""}]}{"type":"drafts","session":"","events":[{"ts":"2026-01-01T00:00:00Z","type":"assistant_delta","text":"","stream_id":""}]}'
const dictionary = { id: 1, bytes: Uint8Array.from(dictionaryText, c => c.charCodeAt(0)) }

type Decompress = (input: Uint8Array, options: {
  dictionary: typeof dictionary
  maxSize: number
  validateChecksum: boolean
}) => Uint8Array

// Accept exactly one bounded frame with a checksum and ID 1. Check the
// window before the decoder allocates history, independently of output size.
function frameSize(bytes: Uint8Array) {
  const data = new DataView(bytes.buffer, bytes.byteOffset, bytes.length)
  const flags = bytes[4]
  const single = (flags & 32) !== 0
  const id = single ? 5 : 6
  const width = flags >>> 6
  if (bytes.length < 12 || bytes.length > maxFrame || data.getUint32(0, true) !== 0xfd2fb528 ||
      (flags & 31) !== 5 || bytes[id] !== 1 || (!single && bytes[5] > 80) || (width !== 1 && width !== 2)) {
    throw new Error('Invalid session frame header')
  }
  const size = width === 1 ? 256 + data.getUint16(id + 1, true) : data.getUint32(id + 1, true)
  if (size > (single ? 1 << 20 : maxFrame)) throw new Error('Session frame too large')
  let pos = id + 1 + (1 << width)
  for (;;) {
    if (pos + 3 > bytes.length - 4) throw new Error('Truncated session frame')
    const block = bytes[pos] | bytes[pos + 1] << 8 | bytes[pos + 2] << 16
    pos += 3 + ((block & 6) === 2 ? 1 : block >>> 3)
    if (block & 1) break
  }
  if (pos + 4 !== bytes.length) throw new Error('Invalid session frame length')
  return size
}

export function sessionCodec(decompress: Decompress) {
  let enabled = typeof TextDecoder !== 'undefined' && typeof BigInt === 'function'
  function decode(buffer: ArrayBuffer) {
    try {
      const frame = new Uint8Array(buffer)
      const size = frameSize(frame)
      const bytes = decompress(frame, { dictionary, maxSize: size, validateChecksum: true })
      if (bytes.length !== size) throw new Error('Invalid session frame size')
      return new TextDecoder().decode(bytes)
    } catch (error) {
      // Retry the next connection using JSON deltas. Never reuse a damaged frame.
      enabled = false
      throw error
    }
  }
  return {
    protocols: () => enabled ? [zstdProtocol, deltaProtocol] : [deltaProtocol],
    message<T>(data: unknown): T {
      if (typeof data === 'string') return JSON.parse(data)
      if (!(data instanceof ArrayBuffer)) throw new Error('Unsupported session frame')
      return JSON.parse(decode(data))
    },
    accept(path: string, method = 'GET') {
      return enabled && method === 'GET' && path.startsWith('/v1/sessions')
        ? mediaType + ', application/json' : 'application/json'
    },
    async text(response: Response) {
      if (response.headers?.get('Content-Type')?.split(';')[0] !== mediaType) return response.text()
      return decode(await response.arrayBuffer())
    },
  }
}

export interface Checkpoint {
  cursor: number
  count: number
  first: string
  digest: string
}

interface Entry {
  type: string
  text?: string
  message_id?: string
  stream_id?: string
}

export interface WindowState<E extends Entry> {
  session: string
  status: string
  events: E[]
  next_cursor: number
  previous_cursor?: number
  checkpoint?: Checkpoint
}

export interface WindowPatch<E extends Entry> {
  session?: string
  status?: string
  events?: E[]
  reset?: boolean
  updates?: { index: number; event: E }[]
  next_cursor?: number
  previous_cursor?: number
  checkpoint?: Checkpoint
  resumed_from?: number
}

// Checkpoints belong to the exact projection cached alongside them. An old
// gateway ignores both fields and returns a reset instead of an unchecked tail.
export function watchWindow(page?: WindowState<Entry> | null) {
  const resume = page?.checkpoint
  return {
    checkpoint: true,
    resume: resume && Number.isSafeInteger(resume.cursor) && resume.cursor === page?.next_cursor ? resume : undefined,
  }
}

export function mergeWindow<E extends Entry>(page: WindowState<E> | null, patch: WindowPatch<E>): WindowState<E> {
  if (patch.reset) {
    return {
      session: patch.session ?? page?.session ?? '', status: patch.status ?? '',
      events: patch.events ?? [], next_cursor: patch.next_cursor ?? 0,
      previous_cursor: patch.previous_cursor ?? 0, checkpoint: patch.checkpoint,
    }
  }
  if (!page || (patch.session && page.session !== patch.session)) throw new Error('Missing session window')
  if (patch.resumed_from !== undefined && page.next_cursor !== patch.resumed_from) {
    if (patch.next_cursor !== undefined && patch.next_cursor <= page.next_cursor) return page
    throw new Error('Stale session window')
  }
  // Timestamps can go backwards. Only the store cursor determines ordering.
  if (patch.next_cursor !== undefined && patch.next_cursor < page.next_cursor) return page
  if (patch.events?.length && patch.next_cursor === page.next_cursor) return page
  const events = page.events.slice()
  for (const { index, event } of patch.updates ?? []) {
    if (!events[index]) throw new Error('Invalid session update')
    events[index] = event
  }
  return {
    ...page, status: patch.status ?? page.status, events: events.concat(patch.events ?? []),
    next_cursor: patch.next_cursor ?? page.next_cursor, checkpoint: patch.checkpoint,
  }
}

interface DraftPatch<E> {
  events?: E[]
  draft_seq?: number
  draft_base?: number
  appends?: string[]
}

// One state per watch, discarded on disconnect, unwatch or transcript reset.
export class Drafts<E extends Entry> {
  private seq = 0
  private events: E[] = []

  apply(msg: DraftPatch<E>): E[] {
    const { draft_base: base, draft_seq: seq, appends } = msg
    if (seq !== undefined && (!Number.isSafeInteger(seq) || seq < 1)) throw new Error('Invalid draft sequence')
    let next = msg.events ?? []
    if (base !== undefined) {
      if (!base || base !== this.seq || seq !== base + 1 || next.length ||
          !Array.isArray(appends) || appends.length !== this.events.length) throw new Error('Missing draft snapshot')
      next = this.events.map((e, i) => {
        if (typeof appends[i] !== 'string') throw new Error('Invalid draft append')
        return { ...e, text: (e.text ?? '') + appends[i] }
      })
    } else if (appends) throw new Error('Missing draft base')
    if (next.length > 8 || next.some(e => !e.stream_id ||
        (e.type !== 'assistant_delta' && e.type !== 'thinking_delta') ||
        new TextEncoder().encode(e.text ?? '').length > 8192)) throw new Error('Invalid draft')
    this.seq = next.length ? seq ?? 0 : 0
    this.events = next
    return next
  }
}

interface Push<E extends Entry> extends WindowPatch<E>, DraftPatch<E> {
  type: string
  view?: string
}

// Filters frames already in flight when a screen changes its subscription.
// A reset or a verified resume always precedes the first draft of a watch.
export class Subscriptions<E extends Entry> {
  private watches = new Map<string, { view: string; drafts?: Drafts<E> }>()

  watch(key: string, view = 'default') {
    this.watches.set(key, { view })
  }

  unwatch(key: string) {
    this.watches.delete(key)
  }

  receive<T extends Push<E>>(message: T): T | undefined {
    if (message.type !== 'transcript' && message.type !== 'drafts') return message
    const watch = this.watches.get(message.session ?? '')
    if (!watch || (message.view && message.view !== watch.view)) return
    if (message.type === 'transcript' && (message.reset || message.resumed_from !== undefined)) {
      watch.drafts = new Drafts()
    }
    if (!watch.drafts) return
    if (message.type === 'drafts') return { ...message, events: watch.drafts.apply(message) }
    return message
  }
}
