import assert from 'node:assert/strict'
import test from 'node:test'
import { api } from '../src/lib/api.ts'
import { detailBlocks } from '../src/lib/turnDetail.ts'
import { legacyReply, messageText } from '../src/lib/promptDisplay.ts'
import { buildTurns, turnParts } from '../src/lib/turns.ts'
import { conversationEvents, mergeSummary, stepLabel } from '../../../shared/conversation-summary.ts'

const event = (order, type, text) => ({ type, text, ts: '', turn_id: 't' + order, turn_order: order })
const text = turn => turn.blocks.map(block => block.text)

test('opening, paging back and streaming use ordered summaries even above the folded page budget', async t => {
  const reply = '完整正文'.repeat(50000) + '最后一段'
  const image = { type: 'image', attachment_id: 'screenshot' }
  const older = { key: 'id:t1', id: 't1', order: 1, blocks: [
    { kind: 'user', text: 'question' }, { kind: 'assistant', text: reply, parts: [{ type: 'text', text: reply }, image] },
  ] }
  const latest = { key: 'id:t2', id: 't2', order: 2, blocks: [
    { kind: 'user', text: 'next' }, { kind: 'assistant', text: 'answer' },
  ] }
  const calls = []
  t.mock.method(globalThis, 'fetch', async url => {
    const { pathname, searchParams: q } = new URL(url)
    assert.ok(pathname.endsWith('/events'))
    assert.equal(q.get('view'), 'summary')
    assert.equal(q.get('include_replies'), 'true')
    assert.equal(q.get('ordered'), 'true')
    assert.equal(q.get('tail'), '20')
    calls.push(q.get('before'))
    return new Response(JSON.stringify(q.has('before')
      ? { ordered: true, turns: [older], next_cursor: 70 }
      : { ordered: true, turns: [latest], next_cursor: 99, previous_cursor: 71 }))
  })
  const ref = { machine: 'mac', engine: 'codex', native_id: 'history' }
  const read = before => api.summary('https://gateway.test', 'token', ref, before, new AbortController().signal)
  const page = await read(0)
  const history = mergeSummary(mergeSummary(undefined, page), await read(page.previous_cursor), page.previous_cursor)
  const live = [event(3, 'user', 'new')]
  const turns = buildTurns(conversationEvents(history, live, 100, true), 'running')
  assert.deepEqual(calls, [null, '71'])
  assert.equal(mergeSummary(history, structuredClone(page)).rows[0], history.rows[0])
  assert.throws(() => mergeSummary(history, { turns: [{ reply_truncated: true }] }))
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

test('progress, two step groups, images and a steer keep their order after completion', () => {
  const stats = { from: 1, to: 3, tools: 2, thinking: 0, kinds: { shell: 2 }, duration_ms: 1500 }
  const row = { key: 'id:t1', id: 't1', order: 1, blocks: [
    { kind: 'user', message_id: 'u1', text: 'question' },
    { kind: 'steps', steps: stats },
    { kind: 'assistant', message_id: 'a1', text: 'progress' },
    { kind: 'user', message_id: 'u2', text: 'steer', parts: [{ type: 'image', attachment_id: 'shot' }] },
    { kind: 'steps', steps: { ...stats, from: 5, to: 7, failed: 1 } },
    { kind: 'assistant', message_id: 'a2', text: 'answer' },
  ] }
  const history = mergeSummary(undefined, { ordered: true, turns: [row], next_cursor: 6 })
  const clipped = [{ ...event(1, 'assistant', 'answer'), message_id: 'a2' }]
  for (const running of [true, false]) {
    const [turn] = buildTurns(conversationEvents(history, clipped, 6, running), running ? 'running' : 'completed')
    const { visible, hidden } = turnParts(turn)
    assert.deepEqual([...visible].map(block => block.text), ['question', 'progress', 'steer', 'answer'])
    assert.deepEqual(hidden.map(block => block.steps.from), [1, 5])
    assert.equal(turn.blocks[3].parts[0].attachment_id, 'shot')
    assert.equal(stepLabel(hidden[0].steps), '已运行 2 条命令 · 1.5 秒')
    assert.match(stepLabel(hidden[1].steps), /1 次失败/)
  }
})

test('a new one-turn page keeps adjacent history, but never bridges a gap', () => {
  const page = order => ({
    ordered: true, turns: [{ key: 'id:t' + order, id: 't' + order, order }],
    next_cursor: order * 10, previous_cursor: (order - 1) * 10,
  })
  const first = mergeSummary(undefined, page(1))
  const adjacent = mergeSummary(first, page(2))
  assert.deepEqual(adjacent.rows.map(row => row.order), [1, 2])
  assert.equal(adjacent.before, 0)
  const gap = mergeSummary(adjacent, page(4))
  assert.deepEqual(gap.rows.map(row => row.order), [4])
  assert.equal(gap.before, 30)
})

test('a final reply and the following prompt may arrive together before the summary refresh', () => {
  const history = mergeSummary(undefined, { ordered: true, next_cursor: 2, turns: [
    { key: 'id:t1', id: 't1', order: 1, blocks: [
      { kind: 'user', text: 'first', message_id: 'u1' }, { kind: 'assistant', text: 'progress', message_id: 'a1' },
    ] },
  ] })
  const live = [
    { ...event(1, 'assistant', 'progress'), message_id: 'a1' },
    { ...event(1, 'assistant', 'final'), message_id: 'a2' },
    { ...event(2, 'user', 'next'), message_id: 'u2' },
  ]
  assert.deepEqual(conversationEvents(history, live, 4, true).map(e => e.text), ['first', 'progress', 'final', 'next'])
})

test('summary preserves errors and watch links even without text fields', () => {
  const watch = { session: 'target', status: 'completed' }
  const history = mergeSummary(undefined, { ordered: true, next_cursor: 2, turns: [
    { key: 'id:t1', id: 't1', order: 1, blocks: [{ kind: 'watch', watch }, { kind: 'error', error: 'failed' }] },
  ] })
  const [turn] = buildTurns(conversationEvents(history, [], 2, false), 'failed')
  assert.equal(turn.blocks[0].watch, watch)
  assert.equal(turn.blocks[1].text, 'failed')
})

test('starting the next turn leaves completed execution groups folded', () => {
  const stats = { from: 1, to: 2, tools: 1, thinking: 0 }
  const history = mergeSummary(undefined, { ordered: true, next_cursor: 3, turns: [
    { key: 'id:t1', id: 't1', order: 1, blocks: [
      { kind: 'user', text: 'first', message_id: 'u' }, { kind: 'steps', steps: stats },
      { kind: 'assistant', text: 'done', message_id: 'a' },
    ] },
  ] })
  const live = [event(1, 'tool', 'ok'), { ...event(1, 'assistant', 'done'), message_id: 'a' }, event(2, 'user', 'next')]
  const shown = conversationEvents(history, live, 4, true)
  assert.deepEqual(shown.map(e => e.type), ['user', 'steps', 'assistant', 'user'])
  assert.equal(shown[1].steps, stats)
})

test('interaction labels override execution while computer summaries keep real counts', () => {
  const step = { tools: 3, thinking: 1, pending: 1 }
  assert.equal(stepLabel(step, '待审批'), '待审批 · 3 个工具 · 1 段思考')
  assert.equal(stepLabel({ tools: 3, kinds: { computer: 1, shell: 2 } }), '1 次电脑操作 · 2 条命令')
  assert.equal(stepLabel({ tools: 0, computer_title: 'Closed window' }), 'Closed window')
})
