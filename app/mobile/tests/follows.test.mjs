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

const { legacyFollows, mergeSessionFlags, togglePinFlags, withPins, readFollows, writeFollows } = await import('../src/lib/follows.ts')
const { api } = await import('../src/lib/api.ts')
const { writeSecret } = await import('../src/lib/storage.ts')

test('legacy follows retire only after confirmation and respect remote removals', async t => {
  const owner = 'owner-scope'
  const refs = ['a', 'b', 'c'].map(native_id => ({ machine: 'mac', engine: 'codex', native_id }))
  const old = new Set(['mac:codex:a', 'mac:codex:b', 'mac:codex:c'])
  await writeFollows(owner, old)
  const visible = [refs[0], { ...refs[1], follow: { value: false, at: 12 } }]
  const { remaining, changes } = legacyFollows(visible, await readFollows(owner))
  assert.deepEqual(remaining, new Set(['mac:codex:a', 'mac:codex:c']))
  assert.deepEqual(changes, { 'mac:codex:a': { pin: { value: true, at: 1 } } })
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

test('old follows and pins share one state and unpin clears both clocks', () => {
  const row = { machine: 'mac', engine: 'codex', native_id: 'a' }
  const local = new Set(['mac:codex:a'])
  const follow = { value: true, at: Date.now() + 1000 }
  const pin = { value: true, at: 23 }
  for (const old of [row, { ...row, follow }, { ...row, pin }, { ...row, follow, pin },
    { ...row, follow, pin: { value: false, at: 24 } }]) {
    const [shown] = withPins([old], local)
    assert.equal(shown.pin.value, true)
    const cleared = togglePinFlags(shown)
    assert.equal(cleared.pin.value, false)
    assert.equal(cleared.follow.value, false)
    assert.equal(cleared.follow.at, cleared.pin.at)
    assert.ok(cleared.pin.at > (old.follow?.at ?? 0))
    const fresh = mergeSessionFlags(old, cleared)
    assert.equal(withPins([fresh], local)[0].pin.value, false)
    assert.deepEqual(legacyFollows([fresh], local).changes, {})
    assert.equal(togglePinFlags(fresh).pin.value, true)
  }
})

test('device-wide follows cannot affect an account whose visible session has the same ref', async () => {
  const session = { machine: 'mac', engine: 'codex', native_id: 'shared' }
  const ref = 'mac:codex:shared'
  await writeSecret('oneagent.followed', JSON.stringify([ref]))
  const first = 'first-scope'
  const second = 'second-scope'
  assert.deepEqual(legacyFollows([session], await readFollows(first)).changes, {})
  await writeFollows(first, new Set([ref]))
  assert.deepEqual(legacyFollows([session], await readFollows(second)).changes, {})
  await writeFollows(second, new Set())
  await writeFollows('', new Set([ref]))
  assert.deepEqual(await readFollows(first), new Set([ref]))
  assert.deepEqual(await readFollows(''), new Set())
})

test('search and live copies merge follow and pin by their own versions', () => {
  const live = { title: 'Current title', follow: { value: true, at: 10 }, pin: { value: false, at: 30 } }
  const result = { title: 'Earlier title', follow: { value: false, at: 20 }, pin: { value: true, at: 15 } }
  assert.deepEqual(mergeSessionFlags(live, result), { ...live, follow: result.follow })
  assert.deepEqual(mergeSessionFlags(result, live), { ...result, pin: live.pin })
})
