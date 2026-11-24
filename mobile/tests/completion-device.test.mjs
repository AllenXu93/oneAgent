import assert from 'node:assert/strict'
import { registerHooks, stripTypeScriptTypes } from 'node:module'
import { readFileSync } from 'node:fs'
import test from 'node:test'

import { boundCompletionTarget } from '../src/lib/completions.ts'
import config, * as native from './fixtures/push.mjs'

const fixture = new URL('./fixtures/push.mjs', import.meta.url).href
const mocked = new Set(['expo', 'expo-constants', 'expo-notifications', 'expo-secure-store', 'react-native'])
registerHooks({
  resolve(specifier, context, next) {
    if (mocked.has(specifier)) return { url: fixture, shortCircuit: true }
    if (['./api', './storage', './format', './completions'].includes(specifier)) specifier += '.ts'
    return next(specifier, context)
  },
  load(url, context, next) {
    if (url.endsWith('/api.ts')) {
      // The existing ApiError uses a TS constructor parameter property.
      return { shortCircuit: true, format: 'module', source: stripTypeScriptTypes(readFileSync(new URL(url), 'utf8'), { mode: 'transform' }) }
    }
    return next(url, context)
  },
})

const { clearCompletionPushes, hasPendingRevocation, notificationScope, pushBinding, setupNotifications, showLocalCompletion, syncDevice, revokeDevice } = await import('../src/lib/completionDevice.ts')
const gateway = 'https://mock.invalid'
const prefs = { enabled: true, preview: false }
const current = () => true

test.beforeEach(() => {
  native.calls.length = 0
  native.secrets.clear()
  native.permission.granted = false
  native.AppState.currentState = 'active'
})

test('explicit opt-in creates the silent channel before prompting and registers only device metadata', async t => {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    requests.push({ url, method: init.method, auth: init.headers.get('authorization'), body: JSON.parse(init.body) })
    return Response.json({ ok: true })
  })
  await syncDevice(gateway, 'mock-owner', prefs, true, current)
  assert.deepEqual(native.calls.map(c => c[0]), ['channel', 'permission', 'prompt', 'token'])
  assert.equal(native.calls[0][2].sound, null)
  assert.equal(native.calls[0][2].enableVibrate, false)
  assert.equal(native.calls[3][1].projectId, 'mock-project')
  const body = { device_id: await pushBinding(notificationScope(gateway, 'mock-owner')), push_token: 'mock-push-token', preview_titles: false }
  assert.deepEqual(requests[0], { url: gateway + '/v1/notifications/devices', method: 'POST', auth: 'Bearer mock-owner', body })

  native.permission.granted = true
  const rotated = { type: 'android', data: 'new-mock-token' }
  await syncDevice(gateway, 'mock-owner', { ...prefs, preview: true }, false, current, rotated)
  assert.equal(native.calls.at(-1)[1].devicePushToken, rotated)
  assert.deepEqual(requests[1].body, { ...body, push_token: rotated.data, preview_titles: true })
  await revokeDevice(gateway, 'different-owner')
  assert.equal(requests.length, 2)
  native.permission.granted = false
  native.calls.length = 0
  assert.equal(await syncDevice(gateway, 'mock-owner', prefs, false, current), '系统权限未开启')
  assert.deepEqual(native.calls.map(c => c[0]), ['channel', 'permission'])
  assert.deepEqual(requests[2], { ...requests[1], method: 'DELETE' })
})

test('a lost registration response can still be revoked on logout', async t => {
  native.permission.granted = true
  const methods = []
  t.mock.method(globalThis, 'fetch', async (_url, init) => {
    methods.push(init.method)
    if (init.method === 'POST') throw new Error('offline')
    return Response.json({})
  })
  await assert.rejects(syncDevice(gateway, 'mock-owner', prefs, false, current))
  assert.equal(await pushBinding(notificationScope(gateway, 'mock-owner')), undefined)
  await revokeDevice(gateway, 'mock-owner')
  await revokeDevice(gateway, 'mock-owner')
  assert.deepEqual(methods, ['POST', 'DELETE'])
})

test('without a push project the device still gets scoped local banners', async t => {
  const fetch = t.mock.method(globalThis, 'fetch', () => { throw new Error('unexpected request') })
  delete config.expoConfig.extra.eas.projectId
  try {
    const app = await import('../src/lib/completionDevice.ts?no-project')
    assert.equal(app.supportsPush, false)
    assert.equal(app.supportsSystem, true)
    assert.equal(await app.syncDevice(gateway, 'mock-owner', prefs, true, current), '系统通知已开启（前台）')
  } finally { config.expoConfig.extra.eas.projectId = 'mock-project' }
  assert.deepEqual(native.calls.map(c => c[0]), ['channel', 'permission', 'prompt'])
  assert.equal(fetch.mock.callCount(), 0)
})

test('the handler surfaces exactly the notifications the app accepts', async () => {
  const notification = { request: { content: { data: { turn_id: 't' } } } }
  let seen = 0
  await setupNotifications(async data => {
    assert.deepEqual(data, notification.request.content.data)
    return ++seen === 1
  })
  for (const show of [true, false]) {
    assert.deepEqual(await native.handler.handleNotification(notification), {
      shouldShowBanner: show, shouldShowList: show, shouldPlaySound: false, shouldSetBadge: false,
    })
  }
})

test('a local banner needs permission and carries only the scoped target', async () => {
  const target = { session: 'mac:codex:abc', turn_id: 'turn-1', status: 'completed' }
  native.permission.granted = false
  assert.equal(await showLocalCompletion(target, 'scope', '私密标题'), false)
  assert.equal(native.calls.some(([kind]) => kind === 'schedule'), false)
  native.permission.granted = true
  assert.equal(await showLocalCompletion(target, 'scope', '私密标题'), true)
  assert.deepEqual(native.calls.at(-1), ['schedule', {
    content: { title: 'oneAgent · 任务完成 · 私密标题', data: { ...target, local_scope: 'scope' }, sound: false },
    trigger: null,
  }])
})

test('gateway baseline and subsequent pages use the existing bearer and explicit cursor', async t => {
  const { api } = await import('../src/lib/api.ts')
  const urls = []
  t.mock.method(globalThis, 'fetch', (url, init) => {
    assert.equal(init.headers.get('authorization'), 'Bearer mock-owner')
    urls.push(url)
    return Response.json({ items: [], next: 12 })
  })
  const baseline = await api.completions(gateway, 'mock-owner', 0, 100)
  await api.completions(gateway, 'mock-owner', baseline.next, 100)
  assert.deepEqual(urls, [0, 12].map(after => gateway + '/v1/notifications/completions?after=' + after + '&limit=100'))
})

test('opt-out waits for an in-flight registration before removing the same device', async t => {
  native.permission.granted = true
  const calls = []
  const posting = Promise.withResolvers()
  const release = Promise.withResolvers()
  t.mock.method(globalThis, 'fetch', async (_url, init) => {
    calls.push([init.method, init.body])
    if (init.method === 'POST') { posting.resolve(); await release.promise }
    return Response.json({})
  })
  const register = syncDevice(gateway, 'mock-owner', prefs, false, current)
  await posting.promise
  const disable = syncDevice(gateway, 'mock-owner', { ...prefs, enabled: false }, false, current)
  release.resolve()
  await Promise.all([register, disable])
  assert.deepEqual(calls.map(c => c[0]), ['POST', 'DELETE'])
  assert.equal(calls[0][1], calls[1][1])
})

test('late pushes cannot open a matching turn under another gateway or bearer', async t => {
  native.permission.granted = true
  t.mock.method(globalThis, 'fetch', async () => Response.json({}))
  const first = notificationScope(gateway, 'old')
  const otherBearer = notificationScope(gateway, 'new')
  const otherGateway = notificationScope('https://other.invalid', 'old')
  await syncDevice(gateway, 'old', prefs, false, current)
  const before = await pushBinding(first)
  assert.ok(before)
  const target = { session: 'machine:engine:id', turn_id: 'turn-1', status: 'completed' }
  const push = { ...target, device_id: before }
  assert.deepEqual(boundCompletionTarget(push, before), target)

  await revokeDevice(gateway, 'old')
  await syncDevice(gateway, 'new', prefs, false, current)
  await syncDevice('https://other.invalid', 'old', prefs, false, current)
  assert.equal(await pushBinding(first), undefined)
  for (const scope of [otherBearer, otherGateway]) {
    const deviceId = await pushBinding(scope)
    assert.ok(deviceId)
    assert.equal(boundCompletionTarget(push, deviceId), null)
  }
  await syncDevice(gateway, 'old', prefs, false, current)
  assert.notEqual(await pushBinding(first), before)
})

test('offline revocation invalidates the binding and stays visible until its original scope retries', async t => {
  native.permission.granted = true
  const methods = []
  let offline = false
  t.mock.method(globalThis, 'fetch', async (_url, init) => {
    methods.push(init.method)
    if (offline && init.method === 'DELETE') throw new Error('offline')
    return Response.json({})
  })
  const scope = notificationScope(gateway, 'old')
  await syncDevice(gateway, 'old', prefs, false, current)
  const original = await pushBinding(scope)
  offline = true
  await assert.rejects(revokeDevice(gateway, 'old'))
  assert.equal(await pushBinding(scope), undefined)

  const restart = await import('../src/lib/completionDevice.ts?restart')
  assert.equal(await restart.hasPendingRevocation(), true)
  assert.equal(await restart.pushBinding(scope), undefined)
  await syncDevice(gateway, 'other-owner', prefs, false, current)
  assert.equal(await hasPendingRevocation(), true)

  offline = false
  await syncDevice(gateway, 'old', prefs, false, current)
  assert.equal(await hasPendingRevocation(), false)
  assert.notEqual(await pushBinding(scope), original)
  assert.deepEqual(methods, ['POST', 'DELETE', 'POST', 'DELETE', 'POST'])
})

test('native notification cleanup neither requests permission nor obtains a token', async () => {
  await clearCompletionPushes()
  assert.deepEqual(native.calls, [['clear-response'], ['clear-tray']])
})

test('completion read marks are scoped and survive first-list initialization', async () => {
  const { loadRead, markRead, initializeRead } = await import('../src/lib/unread.ts')
  const ref = 'machine:engine:id'
  const first = '2026-11-19T12:00:00.000Z'
  const later = '2026-11-19T13:00:00.000Z'
  await markRead(ref, first, 'original-scope')
  await initializeRead([], Date.parse(first))
  await markRead(ref, later, 'next-scope')
  const read = await loadRead()
  assert.equal(read.completionAt['original-scope'][ref], first)
  assert.equal(read.completionAt['next-scope'][ref], later)
  assert.equal(read.at[ref], later)
})
