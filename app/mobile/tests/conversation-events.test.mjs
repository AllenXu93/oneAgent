import assert from 'node:assert/strict'
import test from 'node:test'
import { api } from '../src/lib/api.ts'
import { detailBlocks } from '../src/lib/turnDetail.ts'
import { legacyReply, messageText } from '../src/lib/promptDisplay.ts'
import { buildTurns, turnParts } from '../src/lib/turns.ts'
import { applyTranscript } from '../src/lib/transcript.ts'

const event = (order, type, text) => ({ type, text, ts: '', turn_id: 't' + order, turn_order: order })
const text = turn => turn.blocks.map(block => block.text)

test('opening, paging back and streaming use complete events even above the folded page budget', async t => {
  const reply = '完整正文'.repeat(50000) + '最后一段'
  const image = { type: 'image', attachment_id: 'screenshot' }
  const older = [event(1, 'user', 'question'), { ...event(1, 'assistant', reply),
    parts: [{ type: 'text', text: reply }, image] }]
  const latest = [event(2, 'user', 'next'), event(2, 'assistant', 'answer')]
  const calls = []
  t.mock.method(globalThis, 'fetch', async url => {
    const { pathname, searchParams: q } = new URL(url)
    assert.ok(pathname.endsWith('/events'))
    assert.equal(q.get('view'), null)
    assert.equal(q.get('include_replies'), null)
    assert.equal(q.get('window'), 'true')
    calls.push(q.get('before'))
    return new Response(JSON.stringify(q.has('before')
      ? { events: older, next_cursor: 70 }
      : { events: latest, next_cursor: 99, previous_cursor: 71 }))
  })
  const ref = { machine: 'mac', engine: 'codex', native_id: 'history' }
  const read = before => api.events('https://gateway.test', 'token', ref, 'default', 200, { before })
  const page = await read()
  const previous = await read(page.previous_cursor)
  const live = applyTranscript(page, { events: [event(3, 'user', 'new')], next_cursor: 100 })
  const turns = buildTurns([...previous.events, ...live.events], 'running')
  assert.deepEqual(calls, [null, '71'])
  assert.equal(api.summary, undefined)
  assert.deepEqual(turns.map(turn => turn.id), ['t1', 't2', 't3'])
  const { final } = turnParts(turns[0])
  assert.equal(final.text, reply)
  assert.equal(messageText(final.text, final.parts), reply)
  assert.deepEqual(final.parts.at(-1), image)
  assert.deepEqual(text(turns[1]), ['next', 'answer'])
})

test('a prompt on the preceding page joins a long turn without opening the tool trace', () => {
  const image = { type: 'image', attachment_id: 'prompt' }
  const events = [{ ...event(1, 'user', ''), parts: [image] },
    ...Array.from({ length: 250 }, (_, i) => ({ ...event(1, 'tool', 'ok'), call_id: String(i) })),
    event(1, 'assistant', 'final')]
  const [turn] = buildTurns([...events.slice(0, 52), ...events.slice(52)], 'completed')
  const { visible, hidden } = turnParts(turn)
  assert.equal(hidden.length, 250)
  assert.deepEqual([...visible].map(block => block.kind), ['user', 'assistant'])
  assert.deepEqual([...visible][0].parts, [image])
  const [tool] = detailBlocks({ blocks: [{ kind: 'tool', tool: { name: 'read', call_id: 'a', output_parts: [image] } }] })
  assert.equal(tool.tool.callId, 'a')
  assert.deepEqual(tool.parts, [image])
})

test('Codex Q&A works from the gateway or a complete cached envelope only', () => {
  const item = { questionItemId: '["request_user_input_async","call_abc",0]', question: '选哪个？\n补充', answer: '中文' }
  const wrap = body => '<send_user_message_question_reply>\n' + body + '\n</send_user_message_question_reply>'
  const raw = wrap(JSON.stringify([item]))
  const text = '> 选哪个？\n> 补充\n\n中文'
  assert.equal(legacyReply(raw), text)
  assert.equal(legacyReply(raw.replaceAll('\\"', '"')), text)
  assert.equal(legacyReply(wrap(JSON.stringify([item, item]))), text + '\n\n' + text)
  for (const value of [raw.slice(0, -1), '示例 ' + raw, wrap('[{}]'), wrap('[]'), wrap('not JSON')]) {
    assert.equal(legacyReply(value), value)
  }
  const user_display = { text, files: ['/work/report.md'] }
  const original = { ...event(1, 'user', raw), user_display }
  const [live] = buildTurns([original], 'running')
  assert.equal(live.blocks[0].display, user_display)
  assert.equal(original.text, raw)
  assert.equal(detailBlocks({ blocks: [{ kind: 'user', text: raw, user_display }] })[0].display, user_display)
})

test('events keep steers and their images on both sides of the reply', () => {
  const image = { type: 'image', attachment_id: 'img_a' }
  const user_display = { text: '回答' }
  const [turn] = buildTurns([
    event(1, 'user', 'prompt 1'), { ...event(1, 'user', 'before'), kind: 'steer', parts: [image] },
    event(1, 'assistant', 'reply 1'), { ...event(1, 'user', 'after'), kind: 'steer', user_display },
  ], 'completed')
  assert.deepEqual(text(turn), ['prompt 1', 'before', 'reply 1', 'after'])
  assert.equal(turn.blocks[1].parts[0], image)
  assert.equal(turn.blocks[3].display, user_display)
  assert.equal(messageText('caption', [image]), 'caption')
  const [live] = buildTurns([{ ...event(1, 'assistant', ''), parts: [image] }, event(1, 'assistant', 'end')], 'done')
  assert.equal(turnParts(live).visible.size, 2)
})

test('watch cards survive history, detail, projected streams and raw tool view without duplicates', () => {
  const watch = { session: 'target', turn: 'job', status: 'failed', error: 'first\nstatus: second' }
  const raw = '[oneAgent session notification]\nsession: target\nturn: job\nstatus: failed\nerror: first\nstatus: second'
  const [folded] = buildTurns([{ ...event(1, 'user', raw), user_display: { watch } }], 'completed')
  const detail = { ...folded, blocks: detailBlocks({ blocks: [{ kind: 'watch', ts: '', watch }] }) }
  const live = buildTurns([{ ...event(1, 'user', 'notification'), user_display: { watch } }], 'running')
  const [full] = buildTurns([event(1, 'user', raw)], 'running')
  for (const turn of [folded, detail, live[0], full]) {
    const { visible, hidden } = turnParts(turn)
    assert.deepEqual([...visible].filter(b => b.kind === 'watch').map(b => b.watch), [watch])
    assert.equal(hidden.length, 0)
  }
  const [quoted] = buildTurns([event(1, 'user', 'explain ' + raw)], 'completed')
  assert.equal(quoted.blocks[0].kind, 'user')
})

test('task prompts and quiet checks have the same metadata in history and the live transcript', () => {
  const scheduled = { name: 'report', prompt: 'check', quiet: true }
  const [turn] = buildTurns([
    { ...event(1, 'notice', 'check'), kind: 'scheduled_task', summary: 'report' },
    { ...event(1, 'assistant', 'result'), kind: 'scheduled_no_update' },
  ], 'completed')
  assert.deepEqual(turn.scheduled, scheduled)
  assert.deepEqual(text(turn), ['result'])
})
