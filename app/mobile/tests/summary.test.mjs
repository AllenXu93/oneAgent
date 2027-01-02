import assert from 'node:assert/strict'
import test from 'node:test'
import { completeReply, detailBlocks, mergeSummary, summaryTurns } from '../src/lib/summary.ts'
import { legacyReply, messageText } from '../src/lib/promptDisplay.ts'
import { buildTurns, turnParts } from '../src/lib/turns.ts'

const row = order => ({ key: 'id:t' + order, id: 't' + order, order, user: 'prompt ' + order, reply: 'reply ' + order })
const event = (order, type, text) => ({ type, text, ts: '', turn_id: 't' + order, turn_order: order })
const text = turn => turn.blocks.map(block => block.text)

test('a clipped event tail cannot create an extra page or hide the prompt', () => {
  const history = mergeSummary(undefined, { turns: [row(1)], next_cursor: 426 })
  const clipped = buildTurns([event(1, 'assistant', 'reply 1')], 'done')
  assert.equal(history.before, 0)
  assert.deepEqual(summaryTurns(history, clipped, 426).map(text), [['prompt 1', 'reply 1']])
  assert.deepEqual(summaryTurns(history, [], 0).map(text), [['prompt 1', 'reply 1']])
})

test('a new streamed reply keeps its summary prompt, then yields to the settled row', () => {
  const history = mergeSummary(undefined, { turns: [row(1), row(2)], next_cursor: 42 })
  const draft = buildTurns([event(2, 'assistant', 'streaming')], 'running')
  assert.deepEqual(summaryTurns(history, draft, 42).map(text), [['prompt 1', 'reply 1'], ['prompt 2', 'streaming']])
  const settled = mergeSummary(history, { turns: [row(1), { ...row(2), reply: 'final' }], next_cursor: 44 })
  assert.deepEqual(text(summaryTurns(settled, draft, 42)[1]), ['prompt 2', 'final'])
  const next = buildTurns([event(3, 'user', 'new')], 'running')
  assert.deepEqual(summaryTurns(settled, next, 45).map(t => t.id), ['t1', 't2', 't3'])
})

test('only the summary cursor and ordered rows define paged history, even for a wider watch', () => {
  const history = mergeSummary(undefined, { turns: [row(3), row(4)], previous_cursor: 71, next_cursor: 99 })
  const wide = buildTurns([1, 2, 3, 4].map(n => event(n, 'user', 'prompt ' + n)), 'completed')
  assert.deepEqual(summaryTurns(history, wide, 99).map(text), [['prompt 3', 'reply 3'], ['prompt 4', 'reply 4']])
  const older = mergeSummary(history, { turns: [row(1), row(2)], next_cursor: 70 }, 71)
  assert.equal(older.before, 0)
  const next = mergeSummary(older, { turns: [row(4), row(5)], next_cursor: 102, previous_cursor: 89 })
  assert.deepEqual(next.rows.map(r => r.id), ['t1', 't2', 't3', 't4', 't5'])
  assert.equal(next.before, 0)
  assert.equal(mergeSummary(next, { turns: [row(2)], next_cursor: 70 }, 71), next)
  assert.deepEqual(mergeSummary(next, { next_cursor: 0 }).rows, [])
})

test('image-only prompts and ordered attachments survive projection and tool expansion', () => {
  const image = { type: 'image', attachment_id: 'screenshot' }
  const reply = [{ type: 'text', text: 'result' }, image]
  const page = mergeSummary(undefined, { turns: [{ ...row(1), user: '', user_parts: [image], images: [image], reply_parts: reply }], next_cursor: 5 })
  const [turn] = summaryTurns(page, [], 0)
  assert.deepEqual(turn.blocks.map(b => b.parts), [[image], [image, ...reply]])
  const [tool] = detailBlocks({ blocks: [{ kind: 'tool', tool: { name: 'read', call_id: 'a', output_parts: [image] } }] })
  assert.equal(tool.tool.callId, 'a')
  assert.deepEqual(tool.parts, [image])
})

test('mobile asks for full answers both on opening and on paging back', async t => {
  const { api } = await import('../src/lib/api.ts')
  const calls = []
  t.mock.method(globalThis, 'fetch', async url => {
    calls.push(new URL(url).searchParams)
    return new Response(JSON.stringify({ turns: [], next_cursor: 42 }))
  })
  const ref = { machine: 'mac', engine: 'codex', native_id: 'example' }
  for (const before of [0, 71]) {
    await api.summary('https://gateway.test', 'token', ref, before, new AbortController().signal)
  }
  assert.deepEqual(calls.map(q => [q.get('view'), q.get('include_replies'), q.get('before')]),
    [['summary', 'true', null], ['summary', 'true', '71']])
})

test('older gateways fill a preview without expanding tool logs or losing the ordered images', () => {
  const reply = '长'.repeat(3730) + '末'
  const image = { type: 'image', attachment_id: 'attachment' }
  const preview = { ...row(1), reply: reply.slice(0, 200) + '…', reply_truncated: true, tools: 140,
    reply_parts: [{ type: 'text', text: '预览…' }], reply_message_id: 'answer', images: [image] }
  const parts = [{ type: 'text', text: reply }, image]
  const detail = { key: preview.key, blocks: [
    { kind: 'assistant', text: 'intermediate' },
    { kind: 'tool', tool: { output: 'hidden' } },
    { kind: 'assistant', message_id: 'answer', parts },
    { kind: 'notice', text: 'done' },
  ] }
  const full = completeReply(preview, detail)
  assert.equal(full.reply_truncated, false)
  assert.equal(full.tools, 140)
  const history = mergeSummary(undefined, { turns: [full, row(2)], next_cursor: 99 })
  const [turn] = summaryTurns(history, [], 99)
  assert.deepEqual(text(turn), ['prompt 1', reply])
  assert.deepEqual(turn.blocks.at(-1).parts, [image, ...parts])
  assert.equal(completeReply(preview, { key: preview.key, blocks: [{ kind: 'assistant', text: reply }] }).reply_parts, undefined)
  assert.throws(() => completeReply(preview, { ...detail, key: 'id:other' }))
  assert.throws(() => completeReply({ ...preview, reply_message_id: 'new' }, detail))
  assert.throws(() => completeReply(preview, { key: preview.key, blocks: [] }))
  assert.equal(preview.reply_truncated, true)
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

test('summary keeps steers on both sides of the reply, slots and stable unchanged rows', () => {
  const image = { type: 'image', attachment_id: 'img_a' }
  const user_display = { text: '回答' }
  const page = { next_cursor: 10, turns: [{ ...row(1), steers: [
    { ts: '1', text: 'before', parts: [image] }, { ts: '3', text: 'after', after_reply: true, user_display },
  ] }] }
  const history = mergeSummary(undefined, page)
  const [turn] = summaryTurns(history, [], 10)
  assert.deepEqual(text(turn), ['prompt 1', 'before', 'reply 1', 'after'])
  assert.equal(turn.blocks[1].parts[0], image)
  assert.equal(turn.blocks[3].display, user_display)
  assert.equal(mergeSummary(history, structuredClone(page)).rows[0], history.rows[0])
  assert.equal(messageText('caption', [image]), 'caption')
  const [live] = buildTurns([{ ...event(1, 'assistant', ''), parts: [image] }, event(1, 'assistant', 'end')], 'done')
  assert.equal(turnParts(live).visible.size, 2)
})

test('watch cards survive history, detail, projected streams and raw tool view without duplicates', () => {
  const watch = { session: 'target', turn: 'job', status: 'failed', error: 'first\nstatus: second' }
  const raw = '[oneAgent session notification]\nsession: target\nturn: job\nstatus: failed\nerror: first\nstatus: second'
  const history = mergeSummary(undefined, { turns: [{ ...row(1), steers: [{ ts: '', watch }] }], next_cursor: 42 })
  const [folded] = summaryTurns(history, [], 42)
  const detail = { ...folded, blocks: detailBlocks({ blocks: [{ kind: 'watch', ts: '', watch }] }) }
  const live = buildTurns([{ ...event(1, 'user', 'notification'), user_display: { watch } }], 'running')
  const [full] = buildTurns([event(1, 'user', raw)], 'running')
  const [merged] = summaryTurns(history, live, 43)
  for (const turn of [folded, detail, live[0], full, merged]) {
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
  const history = mergeSummary(undefined, { turns: [{ ...row(1), scheduled }], next_cursor: 1 })
  assert.deepEqual(turn.scheduled, scheduled)
  assert.deepEqual(summaryTurns(history, [], 1)[0].scheduled, scheduled)
  assert.deepEqual(text(turn), ['result'])
})

test('refreshing the same historical reply does not collapse it back to a preview', () => {
  const full = { ...row(1), reply: 'first paragraph\nsecond paragraph', reply_message_id: 'a1', finished_at: 't1' }
  const history = mergeSummary(undefined, { turns: [full], next_cursor: 20 })
  const preview = { ...full, reply: 'first…', reply_truncated: true }
  const refresh = changes => mergeSummary(history, { turns: [{ ...preview, ...changes }, row(2)], next_cursor: 21 }).rows[0]
  assert.equal(refresh({}).reply, full.reply)
  assert.ok(!refresh({}).reply_truncated)
  for (const changes of [{ reply: 'other…' }, { reply_message_id: 'a2' }, { finished_at: 't2' }, { order: 6 },
    { reply_parts: [{ type: 'image', attachment_id: 'updated' }] }]) {
    assert.equal(refresh(changes).reply_truncated, true)
  }
})
