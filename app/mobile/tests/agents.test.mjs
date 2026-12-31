import { test } from 'node:test'
import assert from 'node:assert/strict'

import { mainSession, parentRef } from '../src/lib/agents.ts'

const session = (native_id, parent_thread_id = '', machine = 'mac', engine = 'codex') => ({
  machine, engine, native_id, parent_thread_id,
})

test('agent detail follows parent references outside the current list and up to the main session', async () => {
  const root = session('old-main')
  const worker = session('worker', root.native_id)
  const child = session('child', worker.native_id)
  const seen = []
  const main = await mainSession(child, async ref => {
    seen.push(ref)
    return ref.native_id === 'worker' ? worker : root
  })
  assert.deepEqual(seen, [
    { machine: 'mac', engine: 'codex', native_id: 'worker' },
    { machine: 'mac', engine: 'codex', native_id: 'old-main' },
  ])
  assert.equal(main, root)
})

test('inconsistent or cyclic ancestry cannot open the wrong conversation', async () => {
  const child = session('child', 'parent')
  assert.equal(await mainSession(child, async () => session('parent', 'child')), null)
  assert.equal(await mainSession(child, async () => session('parent', '', 'another-machine')), null)
  assert.equal(parentRef(session('self', 'self')), null)
  await assert.rejects(mainSession(child, async () => { throw new Error('parent not yet synced') }), /not yet synced/)
})
