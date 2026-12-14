import test from 'node:test'
import assert from 'node:assert/strict'

import { draftKey, IDLE_HANDOFF } from '../src/lib/composer-draft.ts'

test('draftKey isolates normal chat from handoff mode for the same source session', () => {
  const source = 'mac:codex:impl-1'
  const chat = draftKey(source)
  const handoff = draftKey(source, { machine: 'mac', engine: 'agy' })

  assert.notEqual(chat, handoff)
  assert.equal(draftKey(source), chat)
  assert.equal(draftKey(source, null), chat)
  assert.equal(draftKey(source, undefined), chat)
})

test('draftKey isolates drafts across source sessions even for the same handoff target', () => {
  const target = { machine: 'linux', engine: 'codex' }
  assert.notEqual(draftKey('mac:codex:session-a', target), draftKey('mac:codex:session-b', target))
  assert.notEqual(draftKey('mac:codex:session-a'), draftKey('mac:codex:session-b'))
})

test('draftKey isolates handoff drafts by destination machine and CLI and restores on return', () => {
  const source = 'mac:codex:impl-1'
  const macAgy = draftKey(source, { machine: 'mac', engine: 'agy' })
  const macCodex = draftKey(source, { machine: 'mac', engine: 'codex' })
  const linuxAgy = draftKey(source, { machine: 'linux', engine: 'agy' })

  assert.equal(new Set([macAgy, macCodex, linuxAgy]).size, 3)
  // Returning from another machine/CLI to the original destination hits the same slot.
  assert.equal(draftKey(source, { machine: 'mac', engine: 'agy' }), macAgy)
})

test('draftKey keeps an unresolved handoff target separate from chat and concrete targets', () => {
  const source = 'mac:codex:impl-1'
  const pending = draftKey(source, { machine: '', engine: '' })
  assert.notEqual(pending, draftKey(source))
  assert.notEqual(pending, draftKey(source, { machine: 'mac', engine: 'agy' }))
})

test('draftKey cannot collide when ids contain colons, spaces, or mode-like prefixes', () => {
  const cases = [
    ['mac:codex:a', { machine: 'b:c', engine: 'd' }],
    ['mac:codex:a', { machine: 'b', engine: 'c:d' }],
    ['mac:codex:a:b', { machine: 'c', engine: 'd' }],
    ['mac:codex:a', null],
    ['handoff\u0000mac\u0000agy', null],
    ['chat\u0000mac:codex:a', { machine: 'x', engine: 'y' }],
    ['同名会话', { machine: '机器 1', engine: 'claude' }],
    ['同名会话', { machine: '机器', engine: '1:claude' }],
  ]
  const keys = cases.map(([source, target]) => draftKey(source, target))
  assert.equal(new Set(keys).size, keys.length)
})

test('IDLE_HANDOFF is inactive with no destination target', () => {
  assert.deepEqual(IDLE_HANDOFF, { active: false, target: null, status: 'idle' })
})
