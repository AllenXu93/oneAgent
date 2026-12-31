import { mergeWindow, Subscriptions, watchWindow, type WindowPatch } from '../../../../shared/session-wire.ts'
import { codec, refOf, type Session, type StreamWindow, type TranscriptEvent } from './api.ts'

interface Push extends WindowPatch<TranscriptEvent> {
  type: string
  view?: string
  full?: boolean
  upsert?: Session[]
  removed?: string[]
  message?: string
}

type History = { transcript?: StreamWindow; drafts?: TranscriptEvent[]; error?: string }
type Watch = {
  view: string
  render: (history: History) => void
  drafts?: TranscriptEvent[]
  page?: StreamWindow
}

// A feed lives for one login. Keep only formal windows in memory, separated
// by view. HTTP fallback pages never overwrite a stream's verified base.
export class GatewayFeed {
  private socket?: WebSocket
  private timer?: ReturnType<typeof setTimeout>
  private attempts = 0
  private watches = new Map<string, Watch>()
  private cache = new Map<string, StreamWindow>()
  private subscriptions = new Subscriptions<TranscriptEvent>()
  private rows = new Map<string, Session>()
  private list: (sessions: Session[]) => void
  private token: string
  ready = false

  constructor(token: string, list: (sessions: Session[]) => void) {
    this.token = token
    this.list = list
  }

  connect() {
    if (this.socket || !this.token || document.hidden) return
    clearTimeout(this.timer)
    const url = new URL('/v1/stream/browser', location.href)
    url.protocol = location.protocol === 'https:' ? 'wss:' : 'ws:'
    let socket: WebSocket
    try {
      socket = new WebSocket(url, codec.protocols())
      socket.binaryType = 'arraybuffer'
    } catch {
      this.retry()
      return
    }
    this.socket = socket
    socket.onopen = () => {
      if (socket !== this.socket) return
      socket.send(JSON.stringify({ token: this.token }))
      socket.send(JSON.stringify({ op: 'list', limit: 100 }))
      for (const [key, watch] of this.watches) this.subscribe(key, watch)
    }
    socket.onmessage = ({ data }) => {
      if (socket !== this.socket || socket.readyState !== WebSocket.OPEN) return
      try {
        const msg = this.subscriptions.receive(codec.message<Push>(data))
        if (msg) this.receive(msg)
      } catch {
        socket.close()
      }
    }
    socket.onclose = () => {
      if (socket !== this.socket) return
      this.pause()
      this.retry()
    }
  }

  private retry() {
    if (!this.token || document.hidden) return
    this.timer = setTimeout(() => this.connect(), Math.min(30_000, 1000 * 2 ** this.attempts))
    this.attempts = Math.min(this.attempts + 1, 5)
  }

  pause() {
    clearTimeout(this.timer)
    this.ready = false
    const socket = this.socket
    this.socket = undefined
    socket?.close()
    this.subscriptions = new Subscriptions()
    for (const watch of this.watches.values()) {
      watch.drafts = undefined
      if (watch.page) watch.render({ transcript: watch.page })
    }
  }

  close() {
    this.token = ''
    this.watches.clear()
    this.rows.clear()
    this.cache.clear()
    this.pause()
  }

  private subscribe(session: string, watch: Watch) {
    if (this.socket?.readyState !== WebSocket.OPEN) return
    this.subscriptions.watch(session, watch.view)
    this.socket.send(JSON.stringify({
      op: 'watch', session, view: watch.view, tail: 200, deltas: true, ...watchWindow(watch.page),
    }))
  }

  watch(session: string, view: string, render: Watch['render']) {
    const key = JSON.stringify([session, view])
    const watch: Watch = { view, render, page: this.cache.get(key) }
    this.cache.delete(key)
    this.watches.set(session, watch)
    this.subscribe(session, watch)
    return () => {
      if (this.watches.get(session) !== watch) return
      this.watches.delete(session)
      this.subscriptions.unwatch(session)
      if (watch.page?.checkpoint && watch.page.events.length <= 400) {
        if (this.cache.size >= 8) this.cache.delete(this.cache.keys().next().value!)
        this.cache.set(key, watch.page)
      }
      if (this.socket?.readyState === WebSocket.OPEN) this.socket.send(JSON.stringify({ op: 'unwatch', session }))
    }
  }

  private receive(msg: Push) {
    if (msg.type === 'sessions') {
      if (msg.full) this.rows.clear()
      for (const row of msg.upsert ?? []) this.rows.set(refOf(row), row)
      for (const key of msg.removed ?? []) this.rows.delete(key)
      this.ready = true
      this.attempts = 0
      this.list([...this.rows.values()])
      return
    }
    const watch = msg.session && this.watches.get(msg.session)
    if (!watch) return
    if (msg.type === 'transcript') {
      watch.page = mergeWindow<TranscriptEvent>(watch.page ?? null, msg)
      if (msg.reset || msg.resumed_from !== undefined) watch.drafts = undefined
      if (watch.drafts?.length) {
        const completed = new Set(watch.page.events.filter(e => e.type === 'assistant' || e.type === 'thinking').map(e => e.stream_id))
        watch.drafts = watch.drafts.filter(e => !completed.has(e.stream_id))
      }
      watch.render({ transcript: watch.page, drafts: watch.drafts })
    } else if (msg.type === 'drafts' && watch.page) {
      watch.drafts = msg.events
      watch.render({ transcript: watch.page, drafts: watch.drafts })
    } else if (msg.type === 'error') {
      watch.page = undefined
      watch.render({ error: msg.message || '同步失败' })
    }
  }
}
