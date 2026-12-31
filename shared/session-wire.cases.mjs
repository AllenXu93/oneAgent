import { readFileSync } from 'node:fs'
import test from 'node:test'
import assert from 'node:assert/strict'
import { deltaProtocol, zstdProtocol, mergeWindow, sessionCodec, Subscriptions, watchWindow } from './session-wire.ts'

// Produced with gatewayhttp.EncodeSession using the raw Go dictionary.
const frame = () => Uint8Array.from(Buffer.from('KLUv/UUAATQAJQIAxAJ0cmFuc2NyaXB0YTpjb2RleDpiaGVsbG8g5LiW55WMICB0ZXN0IDogIn1dfQcAGaUUc6wUKSs/sC08YecB2EG+CEA4it2+', 'base64'))
const session = 'a:codex:b'
const event = { ts: '2026-01-01T00:00:00Z', type: 'assistant', text: 'hello 世界 assistant test stream_id: '.repeat(5) }
const sample = { type: 'transcript', session, events: [event] }

export function wireCases(decompress) {
  test('Go dictionary frame decodes over WebSocket and Fetch, JSON replies remain readable', async () => {
    const codec = sessionCodec((bytes, options) => {
      assert.deepEqual(Buffer.from(options.dictionary.bytes), readFileSync(new URL('../pkg/gatewayhttp/session-v1.dict', import.meta.url)))
      return decompress(bytes, options)
    })
    assert.deepEqual(codec.protocols(), [zstdProtocol, deltaProtocol])
    assert.deepEqual(codec.message(frame().buffer), sample)
    assert.deepEqual(codec.message(JSON.stringify(sample)), sample)
    const media = 'application/vnd.oneagent.session.zstd.v1'
    assert.equal(codec.accept('/v1/sessions'), media + ', application/json')
    assert.equal(codec.accept('/v1/sessions/a/messages', 'POST'), 'application/json')
    const response = new Response(frame(), { headers: { 'Content-Type': media } })
    assert.deepEqual(JSON.parse(await codec.text(response)), sample)
    assert.equal(await codec.text(new Response('[]')), '[]')
  })

  test('checksum, dictionary, window, output size and concatenated frames are checked', () => {
    for (const mutate of [
      f => { f[f.length - 1] ^= 1 }, f => { f[4] &= ~4 }, f => { f[6] = 2 },
      f => { f[5] = 81 }, f => { f[4] = 0x85; f.fill(255, 7, 11) },
      f => new Uint8Array([...f, ...f]),
    ]) {
      const codec = sessionCodec(decompress)
      const bytes = frame()
      assert.throws(() => codec.message((mutate(bytes) ?? bytes).buffer))
      assert.deepEqual(codec.protocols(), [deltaProtocol])
      assert.equal(codec.accept('/v1/sessions'), 'application/json')
    }
  })

  test('resuming replaces tool entries in place and appends once despite clock skew', () => {
    const checkpoint = { cursor: 7, first: 'abc', count: 3, digest: 'digest' }
    const page = mergeWindow(null, { session, reset: true, events: [event], next_cursor: 7, previous_cursor: 4, checkpoint })
    assert.deepEqual(watchWindow(page), { checkpoint: true, resume: checkpoint })
    const suffix = { session, resumed_from: 7, next_cursor: 9, events: [{ ...event, ts: '2025-12-31T22:00:00Z' }],
      updates: [{ index: 0, event: { ...event, text: 'done' } }] }
    const next = mergeWindow(page, suffix)
    assert.equal(next.events.length, 2)
    assert.equal(next.previous_cursor, 4)
    assert.equal(next.events[0].text, 'done')
    assert.equal(page.events[0].text, event.text)
    assert.equal(mergeWindow(next, suffix), next)
    assert.equal(watchWindow(next).resume, undefined)
    assert.throws(() => mergeWindow(page, { ...suffix, resumed_from: 5 }))
    assert.deepEqual(mergeWindow(next, { session, reset: true }).events, [])
  })

  test('draft patches are isolated by watch, clear, view, reset and unwatch', () => {
    const stream = new Subscriptions()
    const snapshot = { type: 'drafts', session, draft_seq: 1, events: [
      { type: 'assistant_delta', text: '你', stream_id: 'a' },
      { type: 'thinking_delta', text: '想', stream_id: 'b' },
    ] }
    const delta = { type: 'drafts', session, draft_seq: 2, draft_base: 1, appends: ['好🐳', '…'] }
    stream.watch(session, 'full')
    assert.equal(stream.receive(delta), undefined)
    stream.receive({ type: 'transcript', session, reset: true })
    const first = stream.receive(snapshot)
    assert.deepEqual(stream.receive(delta).events.map(e => e.text), ['你好🐳', '想…'])
    assert.equal(first.events[0].text, '你')
    assert.throws(() => stream.receive(delta))
    assert.equal(stream.receive({ ...snapshot, view: 'chat' }), undefined)
    stream.receive({ type: 'drafts', session, draft_seq: 3 })
    assert.throws(() => stream.receive(delta))
    stream.receive(snapshot)
    assert.throws(() => stream.receive({ ...delta, appends: ['界'.repeat(3000), ''] }))
    stream.receive({ type: 'transcript', session, reset: true })
    assert.throws(() => stream.receive(delta))
    stream.unwatch(session)
    assert.equal(stream.receive(delta), undefined)
  })
}
