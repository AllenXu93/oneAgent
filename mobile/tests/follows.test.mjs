import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import test from 'node:test'

const fixture = new URL('./fixtures/push.mjs', import.meta.url).href
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'expo-secure-store' || specifier === 'react-native') {
      return { url: fixture, shortCircuit: true }
    }
    if (specifier === './api' || specifier === './storage') specifier += '.ts'
    return next(specifier, context)
  },
})

const { legacyFollows, readFollows, writeFollows } = await import('../src/lib/follows.ts')
const { api } = await import('../src/lib/api.ts')

test('legacy follows retire only after confirmation and respect remote removals', async t => {
  const refs = ['a', 'b', 'c'].map(native_id => ({ machine: 'mac', engine: 'codex', native_id }))
  const old = new Set(['mac:codex:a', 'mac:codex:b', 'mac:codex:c'])
  await writeFollows(old)
  const visible = [refs[0], { ...refs[1], follow: { value: false, at: 12 } }]
  const { remaining, changes } = legacyFollows(visible, await readFollows())
  assert.deepEqual(remaining, new Set(['mac:codex:a', 'mac:codex:c']))
  assert.deepEqual(changes, { 'mac:codex:a': { follow: { value: true, at: 1 } } })
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, 'https://mock.invalid/v1/sessions/flags')
    assert.equal(init.method, 'POST')
    assert.deepEqual(JSON.parse(init.body), changes)
    return Response.json({ ok: true })
  })
  await api.setSessionFlags('https://mock.invalid', 'mock-owner', changes)
  visible[0] = { ...visible[0], ...changes['mac:codex:a'] }
  const confirmed = legacyFollows(visible, remaining)
  assert.deepEqual(confirmed.changes, {})
  assert.deepEqual(confirmed.remaining, new Set(['mac:codex:c']))
})
