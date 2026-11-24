import assert from 'node:assert/strict'
import test from 'node:test'

import { api } from '../src/lib/api.ts'
import { assetKind, base64Size, displayableResults, fileName, imageMime, matchesImagePrompt, resultPending } from '../src/lib/results.ts'
import { buildTurns } from '../src/lib/turns.ts'

const ref = { machine: 'remote:mac', engine: 'codex', native_id: 'conversation' }
const turn = 'turn_a123456789abcdef'
const ts = '2026-11-22T12:00:00Z'
const slot = (id, status = 'ready') => ({ type: 'image', attachment_id: id, status })
const text = value => ({ type: 'text', text: value })

test('pure images and mixed images keep their slots within the owning turn', () => {
  const parts = [text('文字 A'), slot('first'), text('文字 B'), slot('second', 'missing'), slot('first')]
  const native = buildTurns([{ ts, type: 'user', parts }], 'completed')[0]
  assert.equal(native.id, undefined)
  assert.deepEqual(native.blocks[0].parts, parts)

  const events = [
    { ts, turn_id: turn, type: 'user', parts: [slot('only')] },
    { ts, turn_id: turn, type: 'tool_use', call_id: 'call' },
    { ts, turn_id: turn, type: 'tool_result', call_id: 'call', parts },
    { ts, turn_id: turn, type: 'assistant', parts: [slot('response')] },
    { ts, turn_id: 'turn_other', type: 'assistant', text: 'next' },
  ]
  const turns = buildTurns(events, 'completed')
  assert.equal(turns[0].id, turn)
  assert.deepEqual(turns[0].blocks.map(block => block.parts), [[slot('only')], parts, [slot('response')]])
  assert.equal(turns[1].id, 'turn_other')
})

test('image-only echoes settle on matching formal parts, without swallowing text-only messages', () => {
  assert.equal(matchesImagePrompt([text('请查看附带的图片。\n\n'), slot('one'), slot('two')], '', 2), true)
  assert.equal(matchesImagePrompt([slot('one'), text('看图'), slot('two')], '看图', 2), true)
  assert.equal(matchesImagePrompt([text('看图')], '看图', 2), false)
  assert.equal(matchesImagePrompt([text('另一条'), slot('one')], '看图', 1), false)
})

test('file names and image formats are constrained before materializing data', () => {
  assert.equal(fileName('../../报告.html'), '报告.html')
  assert.equal(fileName('..'), '附件')
  assert.equal(imageMime(Buffer.from('RIFF0000WEBP').toString('base64')), 'image/webp')
  assert.equal(imageMime(Buffer.from('RIFF0000WAVE').toString('base64')), undefined)
  assert.equal(base64Size('YWJjZA=='), 4)
})

test('gateway calls send only IDs in message order and read the exact result version', async t => {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    requests.push({ url, init, body: init.body ? JSON.parse(init.body) : undefined })
    return new Response(JSON.stringify({ result: {}, review: { summary: { version: 'v1', status: 'ready' } } }))
  })
  await api.send('https://gateway.test/', 'read-token', ref, '', {
    attachment_ids: ['idSecond', 'idFirst', 'idFirst'], request_id: 'request-fixed-1234', queue: true,
  })
  await api.turnResult('https://gateway.test', 'read-token', ref, turn, { review: { version: 'v1', file_id: 'fileKnown' } })
  await api.attachment('https://gateway.test', 'read-token', ref, 'img_known', true)

  assert.deepEqual(requests[0].body, {
    text: '', queue: true, attachment_ids: ['idSecond', 'idFirst', 'idFirst'], request_id: 'request-fixed-1234',
  })
  assert.equal(requests[1].url, 'https://gateway.test/v1/sessions/remote%3Amac%3Acodex%3Aconversation/turns/' + turn + '/result')
  assert.deepEqual(requests[1].body, { review: { version: 'v1', file_id: 'fileKnown' } })
  assert.match(requests[2].url, /\/attachments\/img_known\?thumbnail=true$/)
  assert.equal(requests[2].url.includes('read-token'), false)
  assert.equal(requests[2].init.headers.get('Authorization'), 'Bearer read-token')
})

test('turn result entry requires an openable diff, image or published file', () => {
  assert.deepEqual(displayableResults(undefined), { files: 0, images: [], artifacts: [] })
  const missing = { id: 'a', status: 'missing' }
  const ready = { id: 'b', status: 'ready' }
  const artifacts = [{ id: 'c', status: 'pending' }, { id: 'd', status: 'ready' }]
  assert.deepEqual(displayableResults({ review: { summary: { status: 'pending', version: 'p', file_count: 3 } },
    images: [missing], artifacts: [] }), { files: 0, images: [], artifacts: [] })
  assert.deepEqual(displayableResults({ review: { summary: { status: 'ready', version: 'v', file_count: 3 } },
    images: [missing, ready], artifacts }), { files: 3, images: [ready], artifacts: [artifacts[1]] })
})

test('preparing results still advertise the entry and artifacts carry a kind', () => {
  assert.equal(resultPending({ review: { summary: { status: 'pending' } } }), true)
  assert.equal(resultPending({ review: { summary: { status: 'ready' } }, artifacts: [{ id: 'a', status: 'pending' }] }), true)
  assert.equal(resultPending({ review: { summary: { status: 'ready' } }, images: [{ id: 'b', status: 'ready' }] }), false)
  assert.equal(assetKind({ name: 'report.html', mime: 'text/html' }), 'HTML')
  assert.equal(assetKind({ name: 'notes.md' }), 'MD')
  assert.equal(assetKind({ name: 'shot.png', mime: 'image/png' }), '图片')
})
