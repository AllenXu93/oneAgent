import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import test from 'node:test'

const native = new URL('./fixtures/push.mjs', import.meta.url).href
registerHooks({
  resolve(specifier, context, next) {
    if (specifier === 'expo-secure-store' || specifier === 'react-native') {
      return { url: native, shortCircuit: true }
    }
    return next(['./api', './storage'].includes(specifier) ? specifier + '.ts' : specifier, context)
  },
})

const { applyTitles, forgetLocalTitle, loadTitles } = await import('../src/lib/titles.ts')
const { readJSON, writeJSON } = await import('../src/lib/storage.ts')

test('local titles apply and clear only within their recorded connection', async () => {
  const session = { machine: 'mac', engine: 'codex', native_id: 'id', title: 'Native title' }
  const owner = 'original-title-scope'
  const other = 'other-title-scope'
  const legacy = { 'mac:codex:id': 'Device-wide title' }
  const scoped = { 'mac:codex:id': 'Connection title' }
  await writeJSON('oneagent.titles', legacy)
  await writeJSON(`oneagent.titles.${owner}`, scoped)

  assert.equal(applyTitles([session], await loadTitles(other))[0], session)
  assert.equal(applyTitles([session], await loadTitles(owner))[0].title, 'Connection title')
  await forgetLocalTitle(other, session)
  assert.deepEqual(await loadTitles(owner), scoped)
  await forgetLocalTitle(owner, session)
  assert.deepEqual(await loadTitles(owner), {})
  assert.deepEqual(await readJSON('oneagent.titles'), legacy)
})
