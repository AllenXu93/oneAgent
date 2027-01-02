import assert from 'node:assert/strict'
import { registerHooks } from 'node:module'
import test from 'node:test'
import { secrets } from './fixtures/push.mjs'
import { api, ApiError } from '../src/lib/api.ts'

const push = new URL('./fixtures/push.mjs', import.meta.url).href
const images = new URL('./fixtures/pending-images.mjs', import.meta.url).href
registerHooks({
  resolve(specifier, context, next) {
    if (['expo', 'expo-secure-store', 'react-native'].includes(specifier)) return { url: push, shortCircuit: true }
    if (['expo-file-system', 'expo-image-picker'].includes(specifier)) return { url: images, shortCircuit: true }
    if (['./storage', './api', './results'].includes(specifier)) specifier += '.ts'
    return next(specifier, context)
  },
})
const { prepareSend, beginPending, clearPending, restorePending, resolvePending, checkpoint, forgetPending } =
  await import('../src/lib/pendingSend.ts')
const { uploadImages } = await import('../src/lib/imageDrafts.ts')
const gateway = 'https://mock.invalid'
const ref = { machine: 'remote:gpu', engine: 'codex', native_id: 'abc' }
const send = { kind: 'send', ref, text: '检查', options: { queue: true, service_tier: 'priority', effort: 'high' } }
const create = { kind: 'create', input: { machine: ref.machine, engine: ref.engine, cwd: '/example', prompt: '新建' } }
const run = (draft, action) => resolvePending('A', gateway, 'fake-token', draft, action, uploadImages)

test.beforeEach(t => {
  secrets.clear()
  t.mock.method(globalThis, 'fetch', () => { throw new Error('unexpected network') })
})

test('after an interrupted upload, continue in slot order with the same key, options and earlier image', async t => {
  const draft = prepareSend(send, [{ uri: 'fake:first' }, { uri: 'fake:second' }])
  const post = t.mock.method(api, 'send', async () => ({ result: { mode: 'queued', turn_id: 't' } }))
  const types = []
  t.mock.method(api, 'uploadImage', async (_gateway, _token, _machine, mime) => {
    types.push(mime)
    if (types.length === 2) throw new Error('lost')
    return { id: 'image' + types.length }
  })
  await beginPending('A', draft)
  await assert.rejects(run(draft, 'first'), /lost/)
  assert.equal(post.mock.callCount(), 0)
  const restored = await restorePending('A', ref)
  assert.deepEqual(restored.uploaded, ['image1'])
  assert.equal((await run(restored, 'check')).state, 'upload')
  assert.equal((await run(restored, 'retry')).state, 'accepted')
  assert.deepEqual(types, ['image/png', 'image/jpeg', 'image/jpeg'])
  assert.deepEqual(post.mock.calls[0].arguments[4], {
    ...send.options, request_id: draft.id, attachment_ids: ['image1', 'image3'],
  })
  assert.equal([...secrets.values()].join('').includes('fake-token'), false)
  assert.equal([...secrets.values()].join('').includes('iVBORw0KGgo'), false)
})

for (const input of [send, create]) {
  test(input.kind + ' lost response survives restart; a pending or accepted receipt never submits twice', async t => {
    const draft = prepareSend(input, [])
    const post = t.mock.method(api, input.kind, async () => { throw new ApiError('timeout', 0) })
    const receipt = t.mock.method(api, input.kind === 'send' ? 'sendReceipt' : 'createReceipt',
      async () => ({ state: 'pending' }))
    await beginPending('A', draft)
    assert.equal((await run(draft, 'first')).state, 'pending')
    const restored = await restorePending('A', input.ref)
    assert.equal(restored.submitted, true)
    assert.equal((await run(restored, 'retry')).state, 'pending')
    const result = input.kind === 'send' ? { turn_id: 'accepted-turn' } : { native_id: 'accepted-session' }
    receipt.mock.mockImplementation(async () => ({ state: 'accepted', result }))
    assert.deepEqual((await run(restored, 'check')).accepted, { kind: input.kind, result })
    assert.equal(receipt.mock.calls.at(-1).arguments.at(-1), draft.id)
    assert.equal(post.mock.callCount(), 1)
    await forgetPending('A', draft.id)
    assert.equal(await restorePending('A', input.ref), undefined)
    assert.notEqual(prepareSend(input, []).id, draft.id)
  })
}

test('no new ID on unknown result, no automatic replay and no retry while receipt is unreachable', async t => {
  const draft = prepareSend(send, [])
  const post = t.mock.method(api, 'send', async () => { throw new ApiError('offline', 0) })
  const check = t.mock.method(api, 'sendReceipt', async () => ({ state: 'unknown' }))
  await beginPending('A', draft)
  await run(draft, 'first')
  const restored = await restorePending('A', ref)
  await run(restored, 'check')
  assert.equal(post.mock.callCount(), 1)
  check.mock.mockImplementation(async () => { throw new ApiError('unreachable', 0) })
  await assert.rejects(run(restored, 'retry'), /unreachable/)
  assert.equal(post.mock.callCount(), 1)
  check.mock.mockImplementation(async () => ({ state: 'unknown' }))
  await Promise.all([run(restored, 'retry'), run(restored, 'retry')])
  assert.equal(post.mock.callCount(), 2)
  assert.equal(post.mock.calls[1].arguments[4].request_id, draft.id)
})

test('scope, slot, late upload, expiry and concurrency protect pending drafts', async t => {
  const draft = prepareSend({ ...send, text: '🚀'.repeat(1800) }, [])
  await Promise.all([beginPending('A', draft), beginPending('A', prepareSend(create, [])), beginPending('B', prepareSend(send, []))])
  await assert.rejects(beginPending('A', prepareSend(send, [])), /待确认/)
  assert.equal((await restorePending('A', ref)).text, draft.text)
  assert.notEqual((await restorePending('B', ref)).id, draft.id)
  assert.equal(await restorePending('A', { ...ref, native_id: 'other' }), undefined)
  await clearPending('A')
  await assert.rejects(checkpoint('A', draft), /失效/)
  assert.equal(await restorePending('A', ref), undefined)
  assert.equal(await restorePending('A'), undefined)
  const now = Date.now()
  t.mock.method(Date, 'now', () => now + 25 * 60 * 60 * 1000)
  assert.equal(await restorePending('B', ref), undefined)
  assert.equal(secrets.size, 0)
})

test('new run receipt encodes the owner machine, engine and request ID without a prompt', async t => {
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, gateway + '/v1/machines/remote%3Agpu/runs/req-123?engine=codex')
    assert.equal(init.body, undefined)
    return new Response('{"state":"unknown"}')
  })
  assert.equal((await api.createReceipt(gateway, 'fake', ref.machine, ref.engine, 'req-123')).state, 'unknown')
})

test('malformed receipt and a connection switch during upload cannot release another POST', async t => {
  const draft = prepareSend(send, [{ uri: 'fake:first' }])
  const post = t.mock.method(api, 'send', async () => ({ result: { mode: 'queued' } }))
  let current = true
  t.mock.method(api, 'uploadImage', async () => { current = false; return { id: 'one' } })
  await beginPending('A', draft)
  await assert.rejects(resolvePending('A', gateway, 'fake', draft, 'first', uploadImages, () => current), /连接/)
  draft.submitted = true
  t.mock.method(api, 'sendReceipt', async () => ({ state: 'accepted' }))
  await assert.rejects(run(draft, 'retry'), /回执/)
  assert.equal(post.mock.callCount(), 0)
})

test('missing temporary images show a safe reselect message without a path', async t => {
  const draft = prepareSend(send, [{ uri: 'fake:expired' }])
  await beginPending('A', draft)
  await assert.rejects(run(draft, 'first'), /重新选择/)
  assert.equal((await restorePending('A', ref)).submitted, false)
})

test('interrupted first draft write leaves no unindexed text chunks on restore or logout', async () => {
  for (const restore of [true, false]) {
    const draft = prepareSend({ ...send, text: '中文'.repeat(2000) }, [])
    await beginPending('A', draft)
    const key = 'oneagent.draft.' + draft.id
    assert.ok(secrets.has(key + '.1'))
    secrets.delete(key) // crash before the committed chunk count
    if (restore) assert.equal(await restorePending('A', ref), undefined)
    else await clearPending('A')
    assert.equal(secrets.size, 0)
  }
})

test('a page reopened mid-upload inherits the final upload and submission checkpoint before retry', async t => {
  const draft = prepareSend(send, [{ uri: 'fake:first' }])
  const ready = Promise.withResolvers()
  const release = Promise.withResolvers()
  const upload = t.mock.method(api, 'uploadImage', async () => {
    ready.resolve()
    await release.promise
    return { id: 'image1' }
  })
  const post = t.mock.method(api, 'send', async () => { throw new ApiError('timeout', 0) })
  const probe = t.mock.method(api, 'sendReceipt', async () => ({ state: 'pending' }))
  await beginPending('A', draft)
  const initial = run(draft, 'first')
  await ready.promise
  const restored = await restorePending('A', ref)
  const joined = run(restored, 'check')
  release.resolve()
  await initial
  assert.equal((await joined).state, 'pending')
  assert.equal(restored.submitted, true)
  assert.deepEqual(restored.uploaded, ['image1'])
  probe.mock.mockImplementation(async () => ({ state: 'accepted', result: { turn_id: 'one' } }))
  assert.equal((await run(restored, 'retry')).state, 'accepted')
  assert.equal(upload.mock.callCount(), 1)
  assert.equal(post.mock.callCount(), 1)
})

test('a malformed upload or empty acceptance cannot silently consume the draft', async t => {
  const draft = prepareSend(send, [{ uri: 'fake:first' }])
  const upload = t.mock.method(api, 'uploadImage', async () => ({}))
  const post = t.mock.method(api, 'send', async () => ({ result: {} }))
  t.mock.method(api, 'sendReceipt', async () => ({ state: 'accepted', result: {} }))
  await beginPending('A', draft)
  await assert.rejects(run(draft, 'first'), /图片/)
  assert.equal(post.mock.callCount(), 0)
  assert.deepEqual((await restorePending('A', ref)).uploaded, [])
  upload.mock.mockImplementation(async () => ({ id: 'image1' }))
  await assert.rejects(run(draft, 'retry'), /回执/)
  assert.equal((await restorePending('A', ref)).submitted, true)
})

test('a malformed queue snapshot cannot remove the local queue or expose unsupported actions', async t => {
  const reply = t.mock.method(globalThis, 'fetch', async () => Response.json({ result: [null] }))
  await assert.rejects(api.queue(gateway, 'fake', ref), /排队列表/)
  const row = { turn_id: 'turn', text: '', steerable: 'false' }
  reply.mock.mockImplementation(async () => Response.json({ result: [row] }))
  await assert.rejects(api.queue(gateway, 'fake', ref), /排队列表/)
  row.steerable = false
  assert.deepEqual((await api.queue(gateway, 'fake', ref)).result, [row])
})

test('interactive startup selects a distinct route and replies send scoped choices or a decision', async t => {
  const sent = []
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    sent.push([new URL(url).pathname, JSON.parse(init.body)])
    return new Response('{}', { status: 200 })
  })
  await api.create(gateway, 'fake', create.input)
  await api.create(gateway, 'fake', { ...create.input, interactive: true })
  assert.deepEqual(sent.slice(0, 2), [['/v1/sessions', create.input], ['/v1/sessions/interactive', create.input]])
  for (const payload of [{ answers: { q: '补充' }, choices: { q: ['A','B'] } }, { decision: 'decline' }]) {
    await api.replyAction(gateway, 'fake', ref, 'turn-a', 'action-b', payload)
    assert.match(sent.at(-1)[0], /\/turns\/turn-a\/actions\/action-b$/)
    assert.deepEqual(sent.at(-1)[1], payload)
  }
})

test('session approval uses the displayed policy and never offers local-only grants', async t => {
  const reply = t.mock.method(globalThis, 'fetch', async () => Response.json({ result: {
    items: [], approval: 'native', approval_options: ['default', 'interactive', 'bypass', 'no-tools'],
  } }))
  const snapshot = await api.queue(gateway, 'fake', ref)
  assert.deepEqual(snapshot.approvalOptions, ['default', 'interactive'])
  reply.mock.mockImplementation(async (url, init) => {
    assert.ok(new URL(url).pathname.endsWith('/approval'))
    assert.equal(init.method, 'POST')
    assert.deepEqual(JSON.parse(init.body), { managed_id: 'm', expected: 'native', mode: 'interactive' })
    return Response.json({ result: 'interactive' })
  })
  assert.equal(await api.setApproval(gateway, 'fake', ref, 'm', snapshot.approval, 'interactive'), 'interactive')
  reply.mock.mockImplementation(async () => Response.json({ result: [] }))
  assert.equal((await api.queue(gateway, 'fake', ref)).approvalOptions, undefined)
  await assert.rejects(api.setApproval(gateway, 'fake', ref, 'm', 'interactive', 'default'), /未同步/)
})
