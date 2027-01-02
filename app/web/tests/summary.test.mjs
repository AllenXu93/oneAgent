import assert from 'node:assert/strict'
import test from 'node:test'
import { api } from '../src/lib/api.ts'
import { mergeSummary, conversationEvents } from '../../../shared/conversation-summary.ts'

test('web reads ordered history and only fetches execution details separately', async t => {
  const calls = []
  t.mock.method(globalThis, 'fetch', async (path, init) => {
    assert.equal(init.headers.get('Authorization'), 'Bearer token')
    const url = new URL(path, 'https://gateway.test')
    assert.equal(url.pathname, '/v1/sessions/mac%2Fchat/events')
    const q = url.searchParams
    calls.push(q.get('view'))
    if (q.get('view') === 'turn') {
      assert.equal(q.get('turn_key'), 'id:t')
      return Response.json({ turn: { key: 'id:t', blocks: [{ kind: 'tool', tool: { output: 'details' } }] } })
    }
    assert.equal(q.get('ordered'), 'true')
    assert.equal(q.get('before'), '54')
    assert.equal(q.get('tail'), '20')
    return Response.json({ ordered: true, next_cursor: 53, turns: [{ key: 'id:t', id: 't', order: 1,
      blocks: [{ kind: 'steps', steps: { from: 0, to: 1, tools: 1, thinking: 0 } }, { kind: 'assistant', text: 'done' }] }] })
  })
  const signal = new AbortController().signal
  const history = mergeSummary(undefined, await api.summary('token', 'mac/chat', 54, signal))
  const messages = conversationEvents(history, [], 53, false)
  assert.deepEqual(calls, ['summary'])
  assert.equal(messages[1].text, 'done')
  const { turn } = await api.turn('token', 'mac/chat', messages[0].turn_key, signal)
  assert.equal(turn.blocks[messages[0].steps.from].tool.output, 'details')
  assert.deepEqual(calls, ['summary', 'turn'])
})
