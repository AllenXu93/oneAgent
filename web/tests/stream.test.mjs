import assert from 'node:assert/strict'
import test from 'node:test'
import { GatewayFeed } from '../src/lib/stream.ts'

test('browser authenticates before subscribing, resumes each view and discards disconnected drafts', t => {
  const sockets = []
  class Socket {
    static OPEN = 1
    readyState = 1
    sent = []
    constructor(url, protocols) {
      assert.equal(String(url), 'wss://local.example/v1/stream/browser')
      assert.equal(protocols[0], 'oneagent.session.zstd.v1')
      sockets.push(this)
    }
    send(text) { this.sent.push(JSON.parse(text)) }
    close() { this.readyState = 3 }
    push(msg) { this.onmessage({ data: JSON.stringify(msg) }) }
  }
  const { WebSocket } = globalThis
  Object.assign(globalThis, { WebSocket: Socket, location: new URL('https://local.example/app/'), document: { hidden: false } })
  t.after(() => {
    globalThis.WebSocket = WebSocket
    delete globalThis.location
    delete globalThis.document
  })
  const rows = [], pages = []
  const feed = new GatewayFeed('secret', list => rows.push(list))
  const session = 'a:b:c'
  const row = { machine: 'a', engine: 'b', native_id: 'c' }
  const checkpoint = { first: 'f', cursor: 1, count: 1, digest: 'd' }
  const stop = feed.watch(session, 'chat', page => pages.push(page))
  feed.connect()
  const [ws] = sockets
  ws.onopen()
  assert.deepEqual(ws.sent[0], { token: 'secret' })
  assert.equal(ws.sent[1].op, 'list')
  assert.equal(ws.sent[2].checkpoint, true)
  assert.equal(ws.binaryType, 'arraybuffer')
  ws.push({ type: 'sessions', full: true, upsert: [row] })
  ws.push({ type: 'sessions', removed: [session] })
  assert.deepEqual(rows, [[row], []])
  ws.push({ type: 'transcript', session, checkpoint, next_cursor: 1, reset: true, events: [{ type: 'user', text: 'a' }] })
  ws.push({ type: 'drafts', session, draft_seq: 1, events: [{ stream_id: 's', type: 'assistant_delta', text: 'b' }] })
  ws.push({ type: 'drafts', session, draft_seq: 2, draft_base: 1, appends: ['c'] })
  assert.equal(pages.at(-1).drafts[0].text, 'bc')
  feed.pause()
  assert.equal(pages.at(-1).drafts, undefined)
  feed.connect()
  const next = sockets[1]
  next.onopen()
  assert.deepEqual(next.sent[2].resume, checkpoint)
  next.push({ type: 'transcript', session, resumed_from: 1, next_cursor: 2, checkpoint: { ...checkpoint, cursor: 2 }, events: [{ type: 'assistant', text: 'bc' }] })
  assert.deepEqual(pages.at(-1).transcript.events.map(e => e.text), ['a', 'bc'])
  stop()
  const stopFull = feed.watch(session, 'full', () => {})
  assert.equal(next.sent.at(-1).resume, undefined)
  stopFull()
  feed.watch(session, 'chat', () => {})
  assert.equal(next.sent.at(-1).resume.cursor, 2)
  feed.close()
  assert.equal(next.readyState, 3)
})
