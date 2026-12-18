import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import test from 'node:test'

import { secrets } from './fixtures/push.mjs'

const fixture = new URL('./fixtures/push.mjs', import.meta.url).href
registerHooks({
  resolve(specifier, context, next) {
    if (['expo', 'expo-secure-store', 'react-native'].includes(specifier)) {
      return { url: fixture, shortCircuit: true }
    }
    if (specifier === './storage') specifier += '.ts'
    return next(specifier, context)
  },
})

const { loadSessionSpeed, saveSessionSpeed, supportsFast } = await import('../src/lib/session-speed.ts')

test('a first turn can save Fast before its native ID is available', async () => {
  secrets.clear()
  const started = { machine: 'mac', engine: 'codex', native_id: '' }
  await saveSessionSpeed('owner-a', started, 'priority', 'managed-1')
  const ref = { ...started, native_id: 'thread-1' }

  assert.equal(await loadSessionSpeed('owner-a', ref, 'managed-1'), 'priority')
  assert.equal(await loadSessionSpeed('owner-b', ref, 'managed-1'), '')
  assert.equal(await loadSessionSpeed('owner-a', { ...ref, machine: 'linux' }, 'managed-1'), '')

  await saveSessionSpeed('owner-a', ref, 'default')
  assert.equal(await loadSessionSpeed('owner-a', ref, 'managed-1'), 'default')
})

test('Fast depends on the selected model or a resolved default', () => {
  const models = [{ id: 'fast', fast: true }, { id: 'standard', fast: false }]
  assert.equal(supportsFast({ models }, ''), false)
  assert.equal(supportsFast({ models, default: 'fast' }, ''), true)
  assert.equal(supportsFast({ models, default: 'fast' }, 'historical'), false)
  assert.equal(supportsFast({ models, default: 'fast' }, 'standard'), false)
  assert.equal(supportsFast({ models, default: 'standard' }, 'fast'), true)
})
