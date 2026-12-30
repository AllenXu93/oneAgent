import assert from 'node:assert/strict'
import test from 'node:test'
import { assistantFeed, assistantTarget, assistantLabel, boundAssistant, visibleAssistant } from '../src/lib/assistantAlerts.ts'

const message = { assistant_id: 'thread-1234', alert_id: '9', alert_kind: 'alarm', assistant_scope: 'store-1234' }

test('assistant taps require matching local scope or active remote device and ignore injected routes', () => {
  const remote = { ...message, device_id: 'phone', url: 'https://bad.example' }
  assert.deepEqual(boundAssistant(remote, 'account', 'phone'), message)
  assert.equal(boundAssistant(remote, 'account', 'other'), undefined)
  assert.equal(boundAssistant(remote, 'account'), undefined)
  assert.equal(boundAssistant({ ...remote, local_scope: 'account' }, 'account', 'phone'), undefined)
  const local = { ...message, local_scope: 'account' }
  assert.deepEqual(boundAssistant(local, 'account'), message)
  assert.equal(boundAssistant(local, 'other'), undefined)
  for (const edit of [{ assistant_id: '../wrong' }, { assistant_scope: '' }, { alert_kind: 'turn' }, { alert_id: '0' }])
    assert.equal(assistantTarget({ ...message, ...edit }), undefined)
})

test('deduplicate across push and polling, allow new stores, mute only the visible assistant', () => {
  const claim = assistantFeed()
  visibleAssistant.current = { scope: 'account', thread: message.assistant_id }
  assert.equal(claim(message, 'account'), false)
  visibleAssistant.current = null
  assert.equal(claim(message, 'account'), false)
  assert.equal(claim({ ...message, assistant_scope: 'other-store' }, 'account'), true)
  assert.equal(claim({ ...message, alert_id: '10' }, 'account'), true)
  for (const alert_kind of ['attention', 'alarm', 'report'])
    assert.match(assistantLabel(assistantTarget({ ...message, alert_kind })), /助理/)
})
