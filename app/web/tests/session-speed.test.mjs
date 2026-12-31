import assert from 'node:assert/strict'
import test from 'node:test'

import { loadSessionSpeed, saveSessionSpeed } from '../src/lib/session-speed.ts'

test('a reopened conversation reads its own saved speed', t => {
  const prefs = new Map()
  const before = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  Object.defineProperty(globalThis, 'localStorage', {
    configurable: true,
    value: {
      getItem: key => prefs.get(key) ?? null,
      setItem: (key, value) => prefs.set(key, value),
    },
  })
  t.after(() => {
    if (before) Object.defineProperty(globalThis, 'localStorage', before)
    else delete globalThis.localStorage
  })
  assert.equal(loadSessionSpeed('mac:codex:one'), '')
  saveSessionSpeed('mac:codex:one', 'priority')
  saveSessionSpeed('mac:codex:two', 'default')
  assert.equal(loadSessionSpeed('mac:codex:one'), 'priority')
  assert.equal(loadSessionSpeed('mac:codex:two'), 'default')
  assert.equal(loadSessionSpeed('linux:codex:one'), '')
})
