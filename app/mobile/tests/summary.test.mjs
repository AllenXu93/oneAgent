import assert from 'node:assert/strict'
import test from 'node:test'
import { completeReply, detailBlocks, mergeSummary, summaryTurns } from '../src/lib/summary.ts'
import { buildTurns } from '../src/lib/turns.ts'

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
