import assert from 'node:assert/strict'
import { Buffer } from 'node:buffer'
import { readFileSync } from 'node:fs'
import { registerHooks } from 'node:module'
import test from 'node:test'
import ts from 'typescript'
import { Platform, secrets } from './fixtures/push.mjs'
import { api, codec } from '../src/lib/api.ts'
import * as wire from '../../../shared/session-wire.ts'

const fixture = new URL('./fixtures/push.mjs', import.meta.url).href
registerHooks({
  resolve(specifier, context, next) {
    if (['expo-secure-store', 'react-native'].includes(specifier)) return { url: fixture, shortCircuit: true }
    if (['./storage', './config', './api'].includes(specifier)) specifier += '.ts'
    return next(specifier, context)
  },
})

const { checkedConnection, forgetToken, verifyConnection, saveConnection, readConnection } = await import('../src/lib/connection.ts')
const { readJSON, readSecret, writeJSON } = await import('../src/lib/storage.ts')
const { DEFAULT_GATEWAY } = await import('../src/lib/config.ts')
const original = { gateway: 'https://first.invalid', token: 'first' }
const next = { gateway: 'https://next.invalid', token: 'second' }

function authProvider(revokeDevice, recordRevocation = () => Promise.resolve()) {
  let slot = 0
  let started = false
  const cells = []
  const react = {
    createContext: () => ({ Provider: 'provider' }),
    useCallback: callback => callback,
    useEffect: effect => { if (!started) effect() },
    useMemo: compute => compute(),
    useRef(initial) { return cells[slot++] ??= { current: initial } },
    useState(initial) {
      const index = slot++
      if (!(index in cells)) cells[index] = initial
      return [cells[index], value => { cells[index] = value }]
    },
  }
  const path = new URL('../src/lib/auth.tsx', import.meta.url)
  const { outputText } = ts.transpileModule(readFileSync(path, 'utf8'), {
    fileName: path.pathname,
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  })
  const modules = {
    react,
    'react/jsx-runtime': { jsx: (_component, props) => props.value },
    './connection': { forgetToken, readConnection, saveConnection, checkedConnection },
    './config': { DEFAULT_GATEWAY },
    './cache': { clearCache: async () => {} },
    './pendingSend': { clearPending: async () => {} },
    './resultFiles': { clearResultFiles: () => {} },
    './completionDevice': {
      clearCompletionPushes: async () => {}, hasPendingRevocation: async () => false,
      notificationScope: (gateway, token) => `${gateway}:${token}`,
      beginDeviceRevocation: (gateway, token) => ({ recorded: recordRevocation(), done: revokeDevice(gateway, token) }),
    },
  }
  const exports = {}
  new Function('exports', 'require', outputText)(exports, name => modules[name])
  return () => {
    slot = 0
    const rendered = exports.AuthProvider({ children: null })
    started = true
    return rendered
  }
}

test.beforeEach(() => {
  secrets.clear()
  secrets.set('oneagent.gateway', original.gateway)
  secrets.set('oneagent.token', original.token)
})

test('fresh installs have no destination and never probe with a token alone', async t => {
  secrets.clear()
  const list = t.mock.method(api, 'list')
  assert.equal(DEFAULT_GATEWAY, '')
  assert.deepEqual(await readConnection(), { gateway: '', token: '' })
  await assert.rejects(verifyConnection(DEFAULT_GATEWAY, 'mock-secret'), /HTTPS/)
  assert.equal(list.mock.callCount(), 0)
})

test('web preview clears legacy credentials without storing new tokens in the browser', async t => {
  const oldStorage = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  const removed = []
  t.after(() => {
    Platform.OS = 'android'
    if (oldStorage) Object.defineProperty(globalThis, 'localStorage', oldStorage)
    else delete globalThis.localStorage
  })
  Platform.OS = 'web'
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: () => 'old-secret', setItem: () => assert.fail('persisted credential'), removeItem: key => removed.push(key),
  } })
  assert.equal((await readConnection()).token, '')
  assert.ok(removed.includes('oneagent.token'))
  await saveConnection(next)
  assert.deepEqual(await readConnection(), next)
  await forgetToken()
  assert.equal((await readConnection()).token, '')
})

test('switching requires an explicit token and checks only the new pair before replacing the original', async t => {
  const list = t.mock.method(api, 'list', async () => { throw new Error('offline') })
  await assert.rejects(verifyConnection(next.gateway, '  '), /令牌/)
  assert.equal(list.mock.callCount(), 0)
  await assert.rejects(verifyConnection('next.invalid/', ' second '), /offline/)
  assert.deepEqual(list.mock.calls[0].arguments, [next.gateway, next.token, 1])
  assert.deepEqual(await readConnection(), original)
  list.mock.mockImplementation(async () => ({ sessions: [], total: 0 }))
  const checked = await verifyConnection(next.gateway, next.token)
  assert.deepEqual(await readConnection(), original)
  await saveConnection(checked)
  assert.deepEqual(await readConnection(), next)
})

test('a failed write never pairs one origin with the other origin’s token on restart', async t => {
  for (const failAt of [1, 2, 3]) {
    secrets.set('oneagent.gateway', original.gateway)
    secrets.set('oneagent.token', original.token)
    let writes = 0
    const setter = t.mock.method(secrets, 'set', (key, value) => {
      if (++writes === failAt) throw new Error('interrupted')
      Map.prototype.set.call(secrets, key, value)
    })
    await assert.rejects(saveConnection(next), /interrupted/)
    setter.mock.restore()
    const restored = await readConnection()
    if (restored.token) assert.deepEqual(restored, original)
  }
})

test('an unreadable stored gateway never sends its saved token to the default address', async () => {
  secrets.delete('oneagent.gateway')
  assert.equal((await readConnection()).token, '')
})

test('credentials are probed only at a valid HTTPS origin', async t => {
  const list = t.mock.method(api, 'list', async () => ({ sessions: [], total: 0 }))
  for (const address of [
    'http://next.invalid', 'file://next.invalid', 'https:///next.invalid', 'https://next.invalid/api',
    'https://next.invalid//', 'https://next.invalid?', 'https://next.invalid#',
    'https://name@next.invalid', 'https://user:password@next.invalid', 'https://next.invalid\\path',
    'next.invalid:0', 'next.invalid:65536', 'next.invalid:', 'next..invalid', 'bad host',
    'https://127.1', 'https://0x7f000001', 'https://0177.0.0.1', 'https://256.0.0.1',
    'https://[2001:db8::1::2]', 'https://[2001:db8:1]', 'https://%6eext.invalid',
  ]) {
    await assert.rejects(verifyConnection(address, 'mock-secret'), /HTTPS/, address)
    secrets.set('oneagent.gateway', address)
    assert.equal((await readConnection()).token, '', address)
  }
  assert.equal(list.mock.callCount(), 0)
  await verifyConnection(' [2001:db8::1]:8443/ ', 'mock-secret')
  await verifyConnection('next.invalid:443', 'mock-secret')
  assert.deepEqual(list.mock.calls.map(call => call.arguments[0]), ['https://[2001:db8::1]:8443', 'https://next.invalid:443'])
})

test('a successful HTTP status verifies credentials only with a gateway list response', async t => {
  const reply = t.mock.method(globalThis, 'fetch', async () => new Response('<html>Proxy login</html>'))
  await assert.rejects(verifyConnection(next.gateway, next.token), /会话列表格式无效/)
  for (const body of [{}, { sessions: null, total: 0 }, { sessions: [null], total: 1 }, { sessions: [], total: -1 }]) {
    reply.mock.mockImplementation(async () => Response.json(body))
    await assert.rejects(verifyConnection(next.gateway, next.token), /会话列表格式无效/)
  }
  reply.mock.mockImplementation(async () => Response.json({ sessions: [], total: 0 }))
  assert.deepEqual(await verifyConnection(next.gateway, next.token), next)
  assert.deepEqual(await readConnection(), original)
})

test('an invalid stored bearer or an address without its stored scheme cannot restore login', async () => {
  for (const address of ['first.invalid', 'https://first.invalid\n']) {
    secrets.set('oneagent.gateway', address)
    assert.deepEqual(await readConnection(), { gateway: '', token: '' })
  }
  secrets.set('oneagent.gateway', original.gateway)
  for (const token of [' ', ' first ', 'broken\nvalue']) {
    secrets.set('oneagent.token', token)
    assert.deepEqual(await readConnection(), { gateway: original.gateway, token: '' })
  }
})

test('deletion failure remains visible and invalidates the stored token when the store can still write', async t => {
  const blocked = t.mock.method(secrets, 'delete', () => { throw new Error('secure storage unavailable') })
  await assert.rejects(forgetToken(), /unavailable/)
  assert.deepEqual(await readConnection(), { gateway: original.gateway, token: '', deletionPending: true })
  blocked.mock.restore()
  await forgetToken()
  assert.equal(secrets.has('oneagent.token'), false)
})

test('strict reads report storage failure and JSON chunks preserve multibyte text', async t => {
  const blocked = t.mock.method(secrets, 'get', () => { throw new Error('unavailable') })
  assert.equal(await readSecret('mock-key'), null)
  await assert.rejects(readSecret('mock-key', true), /unavailable/)
  blocked.mock.restore()
  const content = { message: '汉'.repeat(497) + '🙂'.repeat(751) }
  await writeJSON('mock-key', content)
  for (const [key, part] of secrets) {
    if (!key.startsWith('mock-key.')) continue
    assert.ok(Buffer.byteLength(part, 'utf8') <= 1500)
    assert.doesNotMatch(part, /[\p{Cs}]/u)
  }
  assert.deepEqual(await readJSON('mock-key'), content)
})

test('late unauthorized responses cannot log out a newer connection, even after A–B–A', async () => {
  const render = authProvider(() => Promise.resolve())
  render()
  await new Promise(resolve => setImmediate(resolve))
  const first = render()
  assert.equal(first.token, original.token)
  await first.signIn(next.gateway, next.token)
  const second = render()
  await first.signOut()
  assert.equal(render().token, next.token)
  await second.signIn(original.gateway, original.token)
  const restarted = render()
  await first.signOut()
  assert.equal(first.isCurrentConnection(), false)
  assert.equal(restarted.isCurrentConnection(), true)
  assert.deepEqual(await readConnection(), original)
  await restarted.signOut()
  assert.equal(render().signedIn, false)
})

test('logout blocks local use and provides a deletion retry without waiting for the gateway', async t => {
  const revoke = Promise.withResolvers()
  const called = t.mock.fn(() => revoke.promise)
  const render = authProvider(called)
  render()
  await new Promise(resolve => setImmediate(resolve))
  const first = render()
  const blocked = t.mock.method(secrets, 'delete', () => { throw new Error('storage temporarily unavailable') })
  await first.signOut()
  const pending = render()
  assert.equal(called.mock.callCount(), 1)
  assert.equal(first.isCurrentConnection(), false)
  assert.equal(pending.signedIn, false)
  assert.match(pending.logoutError, /重试/)
  const restart = authProvider(called)
  restart()
  await new Promise(resolve => setImmediate(resolve))
  assert.match(restart().logoutError, /重试/)
  blocked.mock.restore()
  await restart().signOut()
  assert.equal(restart().logoutError, '')
  assert.equal(secrets.has('oneagent.token'), false)
  revoke.resolve()
})

test('connection switching waits for the local revocation record but not the old gateway', async () => {
  const local = Promise.withResolvers()
  const remote = Promise.withResolvers()
  const render = authProvider(() => remote.promise, () => local.promise)
  render()
  await new Promise(resolve => setImmediate(resolve))
  const from = render()
  const switching = from.signIn(next.gateway, next.token)
  assert.equal(from.isCurrentConnection(), false)
  assert.deepEqual(await readConnection(), original)
  local.resolve()
  await switching
  assert.deepEqual(await readConnection(), next)
  assert.equal(render().token, next.token)
  remote.resolve()
})

test('HTTP, WebSocket and device calls use only the verified pair after A → B', async t => {
  const seen = []
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    seen.push([url, init.headers.get('Authorization')])
    return Response.json({ sessions: [], total: 0 })
  })
  const render = authProvider(async (gateway, token) => api.device(gateway, token, 'DELETE', {}))
  render()
  await new Promise(resolve => setImmediate(resolve))
  const from = render()
  const checked = await verifyConnection(next.gateway, next.token)
  await from.signIn(checked.gateway, checked.token)
  const to = render()
  await api.device(to.gateway, to.token, 'POST', {})

  // Execute the real socket constructor path with a non-networking adapter.
  const path = new URL('../src/lib/stream.ts', import.meta.url)
  const { outputText } = ts.transpileModule(readFileSync(path, 'utf8'), {
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
  })
  const cleanups = []
  const modules = {
    react: {
      useCallback: fn => fn, useRef: current => ({ current }), useState: initial => [initial, () => {}],
      useEffect: effect => cleanups.push(effect()),
    },
    'react-native': { Platform: { OS: 'ios' }, AppState: { currentState: 'active', addEventListener: () => ({ remove() {} }) } },
    './api': { codec }, './transcript': {}, '../../../../shared/session-wire.ts': wire,
  }
  class MockSocket {
    constructor(url, protocols, options) {
      seen.push([url, options.headers.Authorization, protocols])
    }
    close() {}
  }
  const exports = {}
  new Function('exports', 'require', 'WebSocket', outputText)(exports, name => modules[name], MockSocket)
  exports.useGatewayStream(to.gateway, to.token, true, { onMessage() {} })
  for (const cleanup of cleanups) cleanup?.()
  assert.deepEqual(seen, [
    [next.gateway + '/v1/sessions?limit=1', 'Bearer second'],
    [original.gateway + '/v1/notifications/devices', 'Bearer first'],
    [next.gateway + '/v1/notifications/devices', 'Bearer second'],
    ['wss://next.invalid/v1/stream', 'Bearer second', [wire.zstdProtocol, wire.deltaProtocol]],
  ])
})

test('message search keeps terms in a POST body and preserves exact event IDs', async t => {
  const session = { machine: 'mac', engine: 'codex', native_id: 'id' }
  const id = '9007199254740993'
  const q = '关键词 %_'
  const signal = new AbortController().signal
  const fetch = t.mock.method(globalThis, 'fetch', async (url, init) => {
    assert.equal(url, 'https://gateway.invalid/v1/messages/search')
    assert.equal(init.method, 'POST')
    assert.deepEqual(JSON.parse(init.body), { q, after: id, machine: 'mac' })
    return Response.json({ hits: [{ session, id }], next_cursor: '' })
  })
  const page = await api.searchSessions('https://gateway.invalid', 'token', { messages: true, machine: 'mac', q, after: id }, signal)
  assert.deepEqual(page.sessions, [session])
  assert.equal(page.hits[0].id, id)
  fetch.mock.mockImplementation(async url => {
    assert.equal(url, 'https://gateway.invalid/v1/sessions/search?q=demo')
    return Response.json({ sessions: [], next_cursor: '' })
  })
  await api.searchSessions('https://gateway.invalid', 'token', { messages: false, q: 'demo' }, signal)
})
