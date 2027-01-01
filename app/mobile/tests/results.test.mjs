import { Buffer } from 'node:buffer'
import { readFileSync } from 'node:fs'
import { stripTypeScriptTypes } from 'node:module'
import assert from 'node:assert/strict'
import test from 'node:test'

import { ApiError, api, refOf } from '../src/lib/api.ts'
import { assetKind, reviewImageUri, base64Size, displayableResults, fileName, imageMime, matchesImagePrompt, resolveGalleryTarget, resultImageCacheKey, resultImageContentTag, resultPending } from '../src/lib/results.ts'
import { buildTurns } from '../src/lib/turns.ts'

const ref = { machine: 'remote:mac', engine: 'codex', native_id: 'conversation' }
const turn = 'turn_a123456789abcdef'
const ts = '2026-11-22T12:00:00Z'
const slot = (id, status = 'ready') => ({ type: 'image', attachment_id: id, status })
const text = value => ({ type: 'text', text: value })

test('pure images and mixed images keep their slots within the owning turn', () => {
  const parts = [text('文字 A'), slot('first'), text('文字 B'), slot('second', 'missing'), slot('first')]
  const native = buildTurns([{ ts, type: 'user', parts }], 'completed')[0]
  assert.equal(native.id, undefined)
  assert.deepEqual(native.blocks[0].parts, parts)

  const events = [
    { ts, turn_id: turn, type: 'user', parts: [slot('only')] },
    { ts, turn_id: turn, type: 'tool_use', call_id: 'call' },
    { ts, turn_id: turn, type: 'tool_result', call_id: 'call', parts },
    { ts, turn_id: turn, type: 'assistant', parts: [slot('response')] },
    { ts, turn_id: 'turn_other', type: 'assistant', text: 'next' },
  ]
  const turns = buildTurns(events, 'completed')
  assert.equal(turns[0].id, turn)
  assert.deepEqual(turns[0].blocks.map(block => block.parts), [[slot('only')], parts, [slot('response')]])
  assert.equal(turns[1].id, 'turn_other')
})

test('image-only echoes settle on matching formal parts, without swallowing text-only messages', () => {
  assert.equal(matchesImagePrompt([text('请查看附带的图片。\n\n'), slot('one'), slot('two')], '', 2), true)
  assert.equal(matchesImagePrompt([slot('one'), text('看图'), slot('two')], '看图', 2), true)
  assert.equal(matchesImagePrompt([text('看图')], '看图', 2), false)
  assert.equal(matchesImagePrompt([text('另一条'), slot('one')], '看图', 1), false)
})

test('file names and image formats are constrained before materializing data', () => {
  assert.equal(fileName('../../报告.html'), '报告.html')
  assert.equal(fileName('..'), '附件')
  assert.equal(imageMime(Buffer.from('RIFF0000WEBP').toString('base64')), 'image/webp')
  assert.equal(imageMime(Buffer.from('RIFF0000WAVE').toString('base64')), undefined)
  assert.equal(base64Size('YWJjZA=='), 4)
})

test('gateway calls send only IDs in message order and read the exact result version', async t => {
  const requests = []
  t.mock.method(globalThis, 'fetch', async (url, init) => {
    requests.push({ url, init, body: init.body ? JSON.parse(init.body) : undefined })
    return new Response(JSON.stringify({ result: {}, review: { summary: { version: 'v1', status: 'ready' } } }))
  })
  await api.send('https://gateway.test/', 'read-token', ref, '', {
    attachment_ids: ['idSecond', 'idFirst', 'idFirst'], request_id: 'request-fixed-1234', queue: true,
  })
  await api.turnResult('https://gateway.test', 'read-token', ref, turn, { review: { version: 'v1', file_id: 'fileKnown' } })
  await api.attachment('https://gateway.test', 'read-token', ref, 'img_known', true)
  await api.attachment('https://gateway.test', 'read-token', ref, 'img_known', false, undefined, turn)
  await api.attachment('https://gateway.test', 'read-token', ref, 'img_known', true, undefined, turn)
  await api.attachment('https://gateway.test', 'read-token', ref, 'img_known', false, undefined, 'short')

  assert.deepEqual(requests[0].body, {
    text: '', queue: true, attachment_ids: ['idSecond', 'idFirst', 'idFirst'], request_id: 'request-fixed-1234',
  })
  assert.equal(requests[1].url, 'https://gateway.test/v1/sessions/remote%3Amac%3Acodex%3Aconversation/turns/' + turn + '/result')
  assert.deepEqual(requests[1].body, { review: { version: 'v1', file_id: 'fileKnown' } })
  assert.match(requests[2].url, /\/attachments\/img_known\?thumbnail=true$/)
  assert.equal(requests[2].url.includes('read-token'), false)
  assert.equal(requests[2].init.headers.get('Authorization'), 'Bearer read-token')
  assert.equal(requests[3].url, 'https://gateway.test/v1/sessions/remote%3Amac%3Acodex%3Aconversation/attachments/img_known?turn_id=' + encodeURIComponent(turn))
  assert.equal(requests[4].url, 'https://gateway.test/v1/sessions/remote%3Amac%3Acodex%3Aconversation/attachments/img_known?thumbnail=true&turn_id=' + encodeURIComponent(turn))
  assert.equal(requests[5].url, 'https://gateway.test/v1/sessions/remote%3Amac%3Acodex%3Aconversation/attachments/img_known')
})

test('turn result entry requires an openable diff, image or published file', () => {
  assert.deepEqual(displayableResults(undefined), { files: 0, images: [], artifacts: [] })
  const missing = { id: 'a', status: 'missing' }
  const ready = { id: 'b', status: 'ready' }
  const artifacts = [{ id: 'c', status: 'pending' }, { id: 'd', status: 'ready' }]
  assert.deepEqual(displayableResults({ review: { summary: { status: 'pending', version: 'p', file_count: 3 } },
    images: [missing], artifacts: [] }), { files: 0, images: [], artifacts: [] })
  assert.deepEqual(displayableResults({ review: { summary: { status: 'ready', version: 'v', file_count: 3 } },
    images: [missing, ready], artifacts }), { files: 3, images: [ready], artifacts: [artifacts[1]] })
})

test('preparing results still advertise the entry and artifacts carry a kind', () => {
  assert.equal(resultPending({ review: { summary: { status: 'pending' } } }), true)
  assert.equal(resultPending({ review: { summary: { status: 'ready' } }, artifacts: [{ id: 'a', status: 'pending' }] }), true)
  assert.equal(resultPending({ review: { summary: { status: 'ready' } }, images: [{ id: 'b', status: 'ready' }] }), false)
  assert.equal(assetKind({ name: 'report.html', mime: 'text/html' }), 'HTML')
  assert.equal(assetKind({ name: 'notes.md' }), 'MD')
  assert.equal(assetKind({ name: 'shot.png', mime: 'image/png' }), '图片')
})

test('resultFiles uses content-addressed URIs and fences delete and out-of-order overwrite races', async () => {
  const resultFilesCode = readFileSync(new URL('../src/lib/resultFiles.ts', import.meta.url), 'utf8')
  const resultFilesWebCode = readFileSync(new URL('../src/lib/resultFiles.web.ts', import.meta.url), 'utf8')
  const stateCode = readFileSync(new URL('../src/lib/resultImageState.ts', import.meta.url), 'utf8')
  const loaderCode = readFileSync(new URL('../src/lib/resultImageLoader.ts', import.meta.url), 'utf8')
  const moduleURL = text => 'data:text/javascript;base64,' + Buffer.from(text).toString('base64')
  const apiURL = new URL('../src/lib/api.ts', import.meta.url).href
  const resultsURL = new URL('../src/lib/results.ts', import.meta.url).href
  const imageZoomURL = new URL('../src/lib/imageZoom.ts', import.meta.url).href
  const stateMod = moduleURL(stripTypeScriptTypes(stateCode.replace("'./results'", JSON.stringify(resultsURL))))
  const webFilesMod = moduleURL(stripTypeScriptTypes(
    resultFilesWebCode
      .replace("'./results'", JSON.stringify(resultsURL))
      .replace("'./resultImageState'", JSON.stringify(stateMod)),
  ))
  const loaderMod = moduleURL(stripTypeScriptTypes(
    loaderCode
      .replace("'./api'", JSON.stringify(apiURL))
      .replace("'./results'", JSON.stringify(resultsURL))
      .replace("'./resultImageState'", JSON.stringify(stateMod)),
  ))

  const expoMod = moduleURL(`
    import { createHash, randomUUID } from 'node:crypto'
    export const uuid = {
      namespace: { url: 'url' },
      v4: () => randomUUID(),
      v5: (value) => {
        const h = createHash('sha1').update(String(value)).digest('hex')
        return h.slice(0, 8) + '-' + h.slice(8, 12) + '-5' + h.slice(13, 16) + '-8' + h.slice(17, 20) + '-' + h.slice(20, 32)
      },
    }
  `)
  const fsMod = moduleURL(`
    export const files = new Map()
    export const dirs = new Set(['file:///cache'])
    export const listed = []
    export const pendingWrites = []
    export let deferWrites = false
    export function setDeferWrites(v) { deferWrites = v }
    export const Paths = { cache: 'file:///cache' }
    export class Directory {
      constructor(parent, name) {
        if (name === 'unavailable-fs') throw new Error('filesystem unavailable')
        const base = typeof parent === 'string' ? parent : parent.uri
        this.name = name
        this.uri = base.replace(/\\/$/, '') + '/' + name
      }
      get exists() { return dirs.has(this.uri) }
      create() {
        let cur = ''
        for (const seg of this.uri.replace(/^file:\\/\\//, '').split('/').filter(Boolean)) {
          cur += '/' + seg
          dirs.add('file://' + cur)
        }
      }
      list() {
        listed.push(this.uri)
        const out = []
        const prefix = this.uri + '/'
        const seenDirs = new Set()
        for (const d of dirs) {
          if (!d.startsWith(prefix)) continue
          const rest = d.slice(prefix.length)
          if (rest && !rest.includes('/') && !seenDirs.has(rest)) {
            seenDirs.add(rest)
            out.push(new Directory(this, rest))
          }
        }
        for (const uri of files.keys()) {
          if (!uri.startsWith(prefix)) continue
          const rest = uri.slice(prefix.length)
          if (rest && !rest.includes('/')) out.push(new File(this, rest))
        }
        return out
      }
      delete() {
        const prefix = this.uri + '/'
        for (const u of [...files.keys()]) if (u.startsWith(prefix)) files.delete(u)
        for (const d of [...dirs]) if (d === this.uri || d.startsWith(prefix)) dirs.delete(d)
      }
    }
    export class File {
      constructor(dir, name) {
        this.dir = dir
        this.name = name
        this.uri = dir.uri + '/' + name
      }
      get exists() { return files.has(this.uri) }
      get size() { return files.get(this.uri)?.size ?? files.get(this.uri)?.data?.length ?? 0 }
      get modificationTime() { return files.get(this.uri)?.mtime ?? 0 }
      create() { files.set(this.uri, { data: '', mtime: Date.now() }) }
      async write(data) {
        if (deferWrites) {
          let release
          const wait = new Promise(resolve => { release = resolve })
          pendingWrites.push({ uri: this.uri, data, release })
          await wait
        }
        if (files.has(this.uri)) files.set(this.uri, { data, mtime: Date.now() })
      }
      moveSync(dest) {
        const entry = files.get(this.uri)
        if (!entry) throw new Error('missing temp')
        files.set(dest.uri, { data: entry.data, mtime: Date.now() })
        files.delete(this.uri)
      }
      delete() { files.delete(this.uri) }
    }
  `)
  const shareMod = moduleURL(`
    export async function isAvailableAsync() { return false }
    export async function shareAsync() {}
  `)
  const fsState = await import(fsMod)
  const stripped = stripTypeScriptTypes(
    resultFilesCode
      .replace("'expo'", JSON.stringify(expoMod))
      .replace("'expo-file-system'", JSON.stringify(fsMod))
      .replace("'expo-sharing'", JSON.stringify(shareMod))
      .replace("'./imageZoom'", JSON.stringify(imageZoomURL))
      .replace("'./results'", JSON.stringify(resultsURL))
      .replace("'./resultImageState'", JSON.stringify(stateMod)),
  )
  const rf = await import(moduleURL(stripped))
  const { loadResultImage } = await import(loaderMod)

  const scope = 'scope-1'
  const session = 'mac:codex:s1'
  const key = resultImageCacheKey('img_1', true)
  const pngA = { name: 'chart.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+X2dIAAAAASUVORK5CYII=' }
  const pngB = { name: 'chart.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==' }
  assert.notEqual(resultImageContentTag(pngA.mime, pngA.data), resultImageContentTag(pngB.mime, pngB.data))

  assert.doesNotThrow(() => rf.clearResultFiles('unavailable-fs'))
  rf.activateResultFiles(scope)
  const ctrl = new AbortController()

  // 1. Replacing bytes produces a brand-new URI and removes the stale file.
  const uriA = await rf.saveResultImage(scope, session, key, pngA, ctrl.signal)
  assert.ok(uriA && fsState.files.get(uriA)?.data === pngA.data)
  const parent = 'file:///cache/oneAgent-results/' + scope
  assert.ok(fsState.listed.includes(parent))
  fsState.listed.length = 0
  const uriB = await rf.saveResultImage(scope, session, key, pngB, ctrl.signal)
  assert.equal(fsState.listed.includes(parent), false, 'under-budget writes should not rescan other sessions')
  assert.ok(uriB && uriB !== uriA)
  assert.equal(fsState.files.has(uriA), false)
  assert.equal(fsState.files.get(uriB)?.data, pngB.data)
  assert.equal(rf.readResultImage(scope, session, key), uriB)

  // 2. Same bytes reuse the existing URI cleanly.
  const uriBAgain = await rf.saveResultImage(scope, session, key, pngB, ctrl.signal)
  assert.equal(uriBAgain, uriB)

  // 3. 404 delete while a slow write is in flight must not let the in-flight write resurrect the image.
  rf.deleteResultImage(scope, session, key)
  assert.equal(rf.readResultImage(scope, session, key), undefined)
  fsState.setDeferWrites(true)
  const slowWrite = rf.saveResultImage(scope, session, key, pngA, ctrl.signal)
  await Promise.resolve()
  assert.equal(fsState.pendingWrites.length, 1)
  rf.deleteResultImage(scope, session, key)
  fsState.pendingWrites.shift().release()
  assert.equal(await slowWrite, undefined)
  assert.equal(rf.readResultImage(scope, session, key), undefined)

  // 4. Older slow write finishing after a newer write must not overwrite the newer image on disk.
  const oldWrite = rf.saveResultImage(scope, session, key, pngA, ctrl.signal)
  await Promise.resolve()
  const newWrite = rf.saveResultImage(scope, session, key, pngB, ctrl.signal)
  await Promise.resolve()
  assert.equal(fsState.pendingWrites.length, 2)
  const [firstPending, secondPending] = fsState.pendingWrites.splice(0, 2)
  secondPending.release()
  const committedNew = await newWrite
  assert.ok(committedNew)
  firstPending.release()
  assert.equal(await oldWrite, undefined)
  const offlineURI = rf.readResultImage(scope, session, key)
  assert.equal(offlineURI, committedNew)
  assert.equal(fsState.files.get(offlineURI)?.data, pngB.data)

  // 5. Request-start epoch protection in loadResultImage against out-of-order HTTP responses & fallbacks.
  fsState.setDeferWrites(false)
  rf.clearResultFiles(scope)
  rf.activateResultFiles(scope)
  const sessRef = { machine: 'mac', engine: 'codex', native_id: 's-race' }
  const sessStr = refOf(sessRef)
  const makeDeps = fetchAttachment => ({
    fetchAttachment,
    purgeResults: (sc, sr) => rf.clearResultFiles(sc, sr),
    readResultImage: rf.readResultImage,
    beginResultImageRequest: rf.beginResultImageRequest,
    finishResultImageRequest: rf.finishResultImageRequest,
    hasActiveSlotRequest: rf.hasActiveSlotRequest,
    isResultImageTokenScopeCurrent: rf.isResultImageTokenScopeCurrent,
    isResultImageRequestValid: rf.isResultImageRequestValid,
    saveResultImageWithToken: rf.saveResultImageWithToken,
    revokeResultImage: rf.revokeResultImage,
    recordResultImageSuccess: rf.recordResultImageSuccess,
    recordResultImageSlotOutcome: rf.recordResultImageSlotOutcome,
    getResultImageSlotOutcome: rf.getResultImageSlotOutcome,
    subscribeResultImageSlot: rf.subscribeResultImageSlot,
    subscribeResultImageSlotKey: rf.subscribeResultImageSlotKey,
    wasResultImagePreviewFallback: rf.wasResultImagePreviewFallback,
  })
  const deferred = () => {
    let resolve, reject
    const promise = new Promise((res, rej) => { resolve = res; reject = rej })
    return { promise, resolve, reject }
  }

  // A message may omit the digest carried by the same turn's result panel.
  for (const messageFirst of [true, false]) {
    const { createHash } = await import('node:crypto')
    const sha = png => createHash('sha256').update(Buffer.from(png.data, 'base64')).digest('hex')
    const version = sha(pngA)
    const id = 'img_cross_entry_' + messageFirst
    let calls = 0
    const deps = makeDeps(async () => {
      if (++calls > 1) throw new ApiError('offline', 503)
      return { ...pngA, version }
    })
    const load = async (online, expected) => {
      const controller = new AbortController()
      const states = []
      await loadResultImage({
        gateway: 'https://gw', token: 't', scope, session: sessRef, id, turnID: turn,
        version: expected, thumbnail: false, online, signal: controller.signal, deps,
        onState: state => states.push(state),
      })
      controller.abort()
      return states.at(-1)
    }
    const saved = await load(true, messageFirst ? undefined : version)
    assert.equal(fsState.files.get(saved.uri)?.data, pngA.data)
    const state = await import(stateMod)
    state.activateResultImageScope('')
    state.activateResultImageScope(scope)
    const cached = await load(false, messageFirst ? version : undefined)
    assert.equal(cached.uri, saved.uri)
    assert.ok(cached.offline && !cached.previewFallback)
    assert.equal(calls, 1)
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey(id, false, turn, sha(pngB))), undefined)
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey(id, false, turn + '2', version)), undefined)
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey(id, true, turn, version)), undefined)
  }

  // 5a. Newer 410 followed by older 200 must neither write to disk nor render a Data URI.
  {
    const d1 = deferred(), d2 = deferred()
    let call = 0
    const s1 = [], s2 = []
    const deps = makeDeps(() => (++call === 1 ? d1.promise : d2.promise))
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_410', thumbnail: true, signal: new AbortController().signal, onState: v => s1.push(v), deps })
    const p2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_410', thumbnail: true, signal: new AbortController().signal, onState: v => s2.push(v), deps })
    d2.reject(new ApiError('gone', 410))
    await p2
    d1.resolve(pngA)
    await p1
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_410', true)), undefined)
    assert.equal(s1.some(v => Boolean(v.uri)), false)
    assert.ok(s1.at(-1)?.error)
    assert.ok(s2.at(-1)?.error)
  }

  // 5b. Two 200 responses arriving out of order must keep newer pngB on disk and in both views.
  {
    const d1 = deferred(), d2 = deferred()
    let call = 0
    const s1 = [], s2 = []
    const deps = makeDeps(() => (++call === 1 ? d1.promise : d2.promise))
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_200', thumbnail: true, signal: new AbortController().signal, onState: v => s1.push(v), deps })
    const p2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_200', thumbnail: true, signal: new AbortController().signal, onState: v => s2.push(v), deps })
    d2.resolve(pngB)
    await p2
    const uriNew = rf.readResultImage(scope, sessStr, resultImageCacheKey('img_200', true))
    assert.ok(uriNew)
    assert.equal(fsState.files.get(uriNew)?.data, pngB.data)
    d1.resolve(pngA)
    await p1
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_200', true)), uriNew)
    assert.equal(fsState.files.get(uriNew)?.data, pngB.data)
    assert.equal(s1.at(-1)?.uri, uriNew)
    assert.equal(s2.at(-1)?.uri, uriNew)
  }

  // 5c. Delayed older 404 after newer 200 must not delete the newer cached image.
  {
    const d1 = deferred(), d2 = deferred()
    let call = 0
    const s1 = [], s2 = []
    const deps = makeDeps(() => (++call === 1 ? d1.promise : d2.promise))
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_404', thumbnail: true, signal: new AbortController().signal, onState: v => s1.push(v), deps })
    const p2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_404', thumbnail: true, signal: new AbortController().signal, onState: v => s2.push(v), deps })
    d2.resolve(pngB)
    await p2
    const uriNew = rf.readResultImage(scope, sessStr, resultImageCacheKey('img_404', true))
    assert.ok(uriNew)
    d1.reject(new ApiError('missing', 404))
    await p1
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_404', true)), uriNew)
    assert.equal(fsState.files.get(uriNew)?.data, pngB.data)
    assert.equal(s1.at(-1)?.uri, uriNew)
    assert.equal(s2.at(-1)?.uri, uriNew)
  }

  // 5d. Slow disk write invalidated by concurrent 404 must not fall back to Data URI.
  {
    fsState.setDeferWrites(true)
    const d1 = deferred(), d2 = deferred()
    let call = 0
    const s1 = [], s2 = []
    const deps = makeDeps(() => (++call === 1 ? d1.promise : d2.promise))
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_slow404', thumbnail: true, signal: new AbortController().signal, onState: v => s1.push(v), deps })
    d1.resolve(pngA)
    await new Promise(r => setTimeout(r, 0))
    assert.equal(fsState.pendingWrites.length, 1)
    const p2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_slow404', thumbnail: true, signal: new AbortController().signal, onState: v => s2.push(v), deps })
    d2.reject(new ApiError('not found', 404))
    await p2
    fsState.pendingWrites.shift().release()
    await p1
    fsState.setDeferWrites(false)
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_slow404', true)), undefined)
    assert.equal(s1.some(v => Boolean(v.uri)), false)
    assert.ok(s1.at(-1)?.error)
  }

  // 5e. Delayed 503 after newer image replaced and deleted the old cached file must return the live URI, not the deleted URI.
  {
    const cacheKey503 = resultImageCacheKey('img_503', true)
    const oldURI = await rf.saveResultImage(scope, sessStr, cacheKey503, pngA, new AbortController().signal)
    assert.ok(oldURI)
    const d1 = deferred(), d2 = deferred()
    let call = 0
    const s1 = [], s2 = []
    const deps = makeDeps(() => (++call === 1 ? d1.promise : d2.promise))
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_503', thumbnail: true, signal: new AbortController().signal, onState: v => s1.push(v), deps })
    const p2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_503', thumbnail: true, signal: new AbortController().signal, onState: v => s2.push(v), deps })
    d2.resolve(pngB)
    await p2
    const liveURI = rf.readResultImage(scope, sessStr, cacheKey503)
    assert.ok(liveURI && liveURI !== oldURI)
    assert.equal(fsState.files.has(oldURI), false)
    d1.reject(new ApiError('offline', 503))
    await p1
    assert.equal(s1.at(-1)?.uri, liveURI)
    assert.notEqual(s1.at(-1)?.uri, oldURI)
  }

  // 5f. Single-request 503 after direct cache replacement/deletion must re-read live disk URI, never the deleted start URI.
  {
    const cacheKey503Solo = resultImageCacheKey('img_503_solo', true)
    const oldURI = await rf.saveResultImage(scope, sessStr, cacheKey503Solo, pngA, new AbortController().signal)
    assert.ok(oldURI)
    const d1 = deferred()
    const s1 = []
    const deps = makeDeps(() => d1.promise)
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_503_solo', thumbnail: true, signal: new AbortController().signal, onState: v => s1.push(v), deps })
    rf.deleteResultImage(scope, sessStr, cacheKey503Solo)
    assert.equal(fsState.files.has(oldURI), false)
    d1.reject(new ApiError('offline', 503))
    await p1
    assert.equal(s1.at(-1)?.uri, undefined)
    assert.ok(s1.at(-1)?.error)
  }

  // 5g. Cross-variant: newer full 410 blocks older thumb 200; older thumb 404 after newer full 200 keeps full cache.
  {
    const dThumb = deferred(), dFull = deferred()
    const sThumb = [], sFull = []
    const deps = makeDeps((_gw, _tok, _s, _id, thumb) => (thumb ? dThumb.promise : dFull.promise))
    const pThumb = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_xvar1', thumbnail: true, signal: new AbortController().signal, onState: v => sThumb.push(v), deps })
    const pFull = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_xvar1', thumbnail: false, signal: new AbortController().signal, onState: v => sFull.push(v), deps })
    dFull.reject(new ApiError('revoked', 410))
    await pFull
    dThumb.resolve(pngA)
    await pThumb
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_xvar1', true)), undefined)
    assert.equal(sThumb.some(v => Boolean(v.uri)), false)
  }
  {
    const dThumb = deferred(), dFull = deferred()
    const sThumb = [], sFull = []
    const deps = makeDeps((_gw, _tok, _s, _id, thumb) => (thumb ? dThumb.promise : dFull.promise))
    const pThumb = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_xvar2', thumbnail: true, signal: new AbortController().signal, onState: v => sThumb.push(v), deps })
    const pFull = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_xvar2', thumbnail: false, signal: new AbortController().signal, onState: v => sFull.push(v), deps })
    dFull.resolve(pngB)
    await pFull
    const fullURI = rf.readResultImage(scope, sessStr, resultImageCacheKey('img_xvar2', false))
    assert.ok(fullURI)
    dThumb.reject(new ApiError('stale', 404))
    await pThumb
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_xvar2', false)), fullURI)
    assert.equal(fsState.files.get(fullURI)?.data, pngB.data)
    // 5i. Full 200 followed by earlier thumb 404 must settle the thumb view instead of spinning forever.
    assert.ok(sThumb.at(-1)?.error)
  }

  // 5h. Older 200 arriving while newer request is still in flight subscribes and adopts the newer settled outcome.
  {
    const d1 = deferred(), d2 = deferred()
    let call = 0
    const s1 = [], s2 = []
    const deps = makeDeps(() => (++call === 1 ? d1.promise : d2.promise))
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_sub', thumbnail: true, signal: new AbortController().signal, onState: v => s1.push(v), deps })
    const p2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_sub', thumbnail: true, signal: new AbortController().signal, onState: v => s2.push(v), deps })
    d1.resolve(pngA)
    await p1
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_sub', true)), undefined)
    assert.equal(s1.length, 0)
    d2.resolve(pngB)
    await p2
    const uriNew = rf.readResultImage(scope, sessStr, resultImageCacheKey('img_sub', true))
    assert.ok(uriNew)
    assert.equal(fsState.files.get(uriNew)?.data, pngB.data)
    assert.equal(s1.at(-1)?.uri, uriNew)
    assert.equal(s2.at(-1)?.uri, uriNew)
  }

  // 5j. Closing the newer concurrent view before older responds promotes the older view to finish cleanly.
  {
    const d1 = deferred(), d2 = deferred()
    let call = 0
    const s1 = [], s2 = []
    const c1 = new AbortController(), c2 = new AbortController()
    const deps = makeDeps(() => (++call === 1 ? d1.promise : d2.promise))
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_abort_pre', thumbnail: true, signal: c1.signal, onState: v => s1.push(v), deps })
    const p2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_abort_pre', thumbnail: true, signal: c2.signal, onState: v => s2.push(v), deps })
    c2.abort()
    d2.reject(new Error('aborted'))
    await p2
    d1.resolve(pngA)
    await p1
    const liveURI = rf.readResultImage(scope, sessStr, resultImageCacheKey('img_abort_pre', true))
    assert.ok(liveURI)
    assert.equal(s1.at(-1)?.uri, liveURI)
    assert.equal(s2.length, 0)
  }

  // 5k. Older view already waiting on newer view retries and settles when the newer view is closed/aborted.
  {
    const d1 = deferred(), d2 = deferred(), d3 = deferred()
    let call = 0
    const s1 = [], s2 = []
    const c1 = new AbortController(), c2 = new AbortController()
    const deps = makeDeps(() => {
      call++
      if (call === 1) return d1.promise
      if (call === 2) return d2.promise
      return d3.promise
    })
    const p1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_abort_wait', thumbnail: true, signal: c1.signal, onState: v => s1.push(v), deps })
    const p2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_abort_wait', thumbnail: true, signal: c2.signal, onState: v => s2.push(v), deps })
    d1.resolve(pngA)
    await p1
    assert.equal(s1.length, 0)
    c2.abort()
    d2.reject(new Error('aborted'))
    await p2
    assert.equal(call, 3)
    d3.resolve(pngB)
    await new Promise(r => setTimeout(r, 10))
    const liveURI = rf.readResultImage(scope, sessStr, resultImageCacheKey('img_abort_wait', true))
    assert.ok(liveURI)
    assert.equal(fsState.files.get(liveURI)?.data, pngB.data)
    assert.equal(s1.at(-1)?.uri, liveURI)
  }

  // 5l. Newer full 404 deleting the saved thumb in the microtask gap before loadResultImage resumes must never publish the deleted URI.
  {
    const dThumb = deferred(), dFull = deferred()
    const sThumb = [], sFull = []
    const baseDeps = makeDeps((_gw, _tok, _s, _id, thumb) => (thumb ? dThumb.promise : dFull.promise))
    let pFull
    const deps = {
      ...baseDeps,
      async saveResultImageWithToken(sc, sr, k, content, sig, tok) {
        const res = await baseDeps.saveResultImageWithToken(sc, sr, k, content, sig, tok)
        if (tok.thumbnail && res.status === 'saved') {
          // Simulate a newer full-image 404 completing and deleting the file before loadResultImage resumes.
          dFull.reject(new ApiError('gone', 404))
          await pFull
          assert.equal(fsState.files.has(res.uri), false)
        }
        return res
      },
    }
    const pThumb = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_microgap', thumbnail: true, signal: new AbortController().signal, onState: v => sThumb.push(v), deps })
    pFull = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_microgap', thumbnail: false, signal: new AbortController().signal, onState: v => sFull.push(v), deps })
    dThumb.resolve(pngA)
    await pThumb
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_microgap', true)), undefined)
    assert.equal(sThumb.some(v => Boolean(v.uri)), false)
    assert.ok(sThumb.at(-1)?.error)
  }

  // 5m. Old thumb -> full -> new thumb -> cancel new thumb -> old thumb saves -> full returns 404 before UI update must never publish deleted URI.
  {
    const dThumb1 = deferred(), dFull = deferred(), dThumb2 = deferred()
    const sThumb1 = [], sFull = [], sThumb2 = []
    let thumbCalls = 0
    const baseDeps = makeDeps((_gw, _tok, _s, _id, thumb) => {
      if (!thumb) return dFull.promise
      return ++thumbCalls === 1 ? dThumb1.promise : dThumb2.promise
    })
    let pFull
    const deps = {
      ...baseDeps,
      async saveResultImageWithToken(sc, sr, k, content, sig, tok) {
        const res = await baseDeps.saveResultImageWithToken(sc, sr, k, content, sig, tok)
        if (tok.thumbnail && res.status === 'saved') {
          dFull.reject(new ApiError('gone', 404))
          await pFull
          assert.equal(fsState.files.has(res.uri), false)
        }
        return res
      },
    }
    const c1 = new AbortController(), cFull = new AbortController(), c2 = new AbortController()
    const pThumb1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_cancel_404', thumbnail: true, signal: c1.signal, onState: v => sThumb1.push(v), deps })
    pFull = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_cancel_404', thumbnail: false, signal: cFull.signal, onState: v => sFull.push(v), deps })
    const pThumb2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_cancel_404', thumbnail: true, signal: c2.signal, onState: v => sThumb2.push(v), deps })
    c2.abort()
    dThumb2.reject(new Error('aborted'))
    await pThumb2
    dThumb1.resolve(pngA)
    await pThumb1
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey('img_cancel_404', true)), undefined)
    assert.equal(sThumb1.some(v => Boolean(v.uri)), false)
    assert.ok(sThumb1.at(-1)?.error)
  }

  // 5n. Earlier thumbnail waiter notified on cache hit must clear its deleted URI when a subsequent full-image 404 deletes disk cache.
  {
    const id = 'img_waiter_cache_404'
    const thumbKey = resultImageCacheKey(id, true)
    const preURI = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(preURI && fsState.files.has(preURI))

    const dThumb1 = deferred(), dThumb2 = deferred(), dFull = deferred()
    const sThumb1 = [], sThumb2 = [], sFull = []
    let thumbCalls = 0
    const baseDeps = makeDeps((_gw, _tok, _s, _id, thumb) => {
      if (!thumb) return dFull.promise
      return ++thumbCalls === 1 ? dThumb1.promise : dThumb2.promise
    })
    let pFull
    const deps = {
      ...baseDeps,
      async saveResultImageWithToken(sc, sr, k, content, sig, tok) {
        // Hits existing disk cache and notifies waiting subscriber T1 synchronously.
        const res = await baseDeps.saveResultImageWithToken(sc, sr, k, content, sig, tok)
        if (tok.thumbnail && res.status === 'saved') {
          // Subsequent full-image 404 arrives before T2 resumes and deletes the cached file.
          dFull.reject(new ApiError('gone', 404))
          await pFull
          assert.equal(fsState.files.has(res.uri), false)
        }
        return res
      },
    }
    const c1 = new AbortController(), c2 = new AbortController(), cFull = new AbortController()
    const pThumb1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, signal: c1.signal, onState: v => sThumb1.push(v), deps })
    const pThumb2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, signal: c2.signal, onState: v => sThumb2.push(v), deps })
    pFull = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, signal: cFull.signal, onState: v => sFull.push(v), deps })

    // T1 settles first as superseded and subscribes to slot notifications.
    dThumb1.resolve(pngA)
    await pThumb1
    // T2 hits cache, notifies T1, then full-image 404 deletes the file.
    dThumb2.resolve(pngA)
    await pThumb2

    assert.equal(rf.readResultImage(scope, sessStr, thumbKey), undefined)
    assert.equal(sThumb1.at(-1)?.uri, undefined)
    assert.ok(sThumb1.at(-1)?.error)
    assert.equal(sThumb2.at(-1)?.uri, undefined)
    assert.ok(sThumb2.at(-1)?.error)

    // Also verify post-resolution 404 revokes an already-mounted winning view.
    c1.abort()
    c2.abort()
    cFull.abort()
    const id2 = 'img_mounted_post_404'
    const dMountThumb = deferred(), dMountFull = deferred()
    const sMountThumb = [], sMountFull = []
    const deps2 = makeDeps((_gw, _tok, _s, _id, thumb) => (thumb ? dMountThumb.promise : dMountFull.promise))
    const cm1 = new AbortController(), cm2 = new AbortController()
    const pMT = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: id2, thumbnail: true, signal: cm1.signal, onState: v => sMountThumb.push(v), deps: deps2 })
    dMountThumb.resolve(pngA)
    await pMT
    assert.ok(sMountThumb.at(-1)?.uri)
    const pMF = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: id2, thumbnail: false, signal: cm2.signal, onState: v => sMountFull.push(v), deps: deps2 })
    dMountFull.reject(new ApiError('gone', 404))
    await pMF
    assert.equal(rf.readResultImage(scope, sessStr, resultImageCacheKey(id2, true)), undefined)
    assert.equal(sMountThumb.at(-1)?.uri, undefined)
    assert.ok(sMountThumb.at(-1)?.error)
    cm1.abort()
    cm2.abort()
  }

  // 5o. Web Data URI fallback must not retain full Base64 Data URIs in slotOutcomes after previews close.
  {
    let lastTok
    const webDeps = {
      ...makeDeps(async () => pngA),
      readResultImage: () => undefined,
      beginResultImageRequest: (...args) => {
        lastTok = rf.beginResultImageRequest(...args)
        return lastTok
      },
      saveResultImageWithToken: async (_sc, _sr, _k, _content, sig, tok) => {
        if (sig.aborted) return { status: 'invalidated', revoked: false }
        const check = rf.isResultImageRequestValid(tok)
        return check.valid ? { status: 'fallback' } : { status: 'invalidated', revoked: check.revoked }
      },
    }
    const tokens = []
    for (const id of ['web_full_1', 'web_full_2', 'web_full_3']) {
      const states = []
      const c = new AbortController()
      await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, signal: c.signal, onState: v => states.push(v), deps: webDeps })
      assert.ok(states.at(-1)?.uri?.startsWith('data:image/png;base64,'))
      tokens.push(lastTok)
      c.abort()
      assert.equal(rf.getResultImageSlotOutcome(lastTok), undefined)
    }
    for (const tok of tokens) {
      assert.equal(rf.getResultImageSlotOutcome(tok), undefined)
    }

    // Concurrent Web views still share the Data URI while in-flight and release it once all finish.
    const dW1 = deferred(), dW2 = deferred()
    let calls = 0
    const concTokens = []
    const concWebDeps = {
      ...webDeps,
      beginResultImageRequest: (...args) => {
        const tok = rf.beginResultImageRequest(...args)
        concTokens.push(tok)
        return tok
      },
      fetchAttachment: () => (++calls === 1 ? dW1.promise : dW2.promise),
    }
    const sW1 = [], sW2 = []
    const cw1 = new AbortController(), cw2 = new AbortController()
    const pW1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'web_conc', thumbnail: false, signal: cw1.signal, onState: v => sW1.push(v), deps: concWebDeps })
    const pW2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'web_conc', thumbnail: false, signal: cw2.signal, onState: v => sW2.push(v), deps: concWebDeps })
    dW2.resolve(pngB)
    await pW2
    assert.ok(rf.getResultImageSlotOutcome(concTokens[1])?.uri?.startsWith('data:image/png;base64,'))
    dW1.resolve(pngA)
    await pW1
    assert.ok(sW2.at(-1)?.uri?.startsWith('data:image/png;base64,'))
    assert.equal(sW1.at(-1)?.uri, sW2.at(-1)?.uri)
    cw1.abort()
    cw2.abort()
    assert.equal(rf.getResultImageSlotOutcome(concTokens[0]), undefined)
    assert.equal(rf.getResultImageSlotOutcome(concTokens[1]), undefined)
  }

  // 5p. Full-image 503 fallback to cached thumbnail A must update to B when thumbnail cache replaces A and deletes A.
  {
    const id = 'img_full_503_preview_replace'
    const thumbKey = resultImageCacheKey(id, true)
    const uriA = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(uriA && fsState.files.has(uriA))

    const sFull = [], sThumb = []
    const deps = makeDeps(async (_gw, _tok, _s, _id, thumb) => {
      if (!thumb) throw new ApiError('offline', 503)
      return pngB
    })
    const cFull = new AbortController(), cThumb = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, signal: cFull.signal, onState: v => sFull.push(v), deps })
    assert.equal(sFull.at(-1)?.uri, uriA)
    assert.equal(sFull.at(-1)?.offline, true)

    // Thumbnail refresh writes B and deletes A from disk.
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, signal: cThumb.signal, onState: v => sThumb.push(v), deps })
    const uriB = sThumb.at(-1)?.uri
    assert.ok(uriB && uriB !== uriA)
    assert.equal(fsState.files.has(uriA), false)
    assert.equal(fsState.files.has(uriB), true)
    // Mounted full-image view must no longer reference deleted uriA and must switch to live uriB.
    assert.equal(sFull.at(-1)?.uri, uriB)
    assert.equal(sFull.at(-1)?.offline, true)
    cFull.abort()
    cThumb.abort()
  }

  // 5q. Web Data URI thumbnail cleared by sibling full-image 404 while newer thumb is in-flight must disappear and settle to error if newer thumb fails.
  {
    const id = 'web_thumb_cleared_404'
    const dThumb1 = deferred(), dFull = deferred(), dThumb2 = deferred()
    let thumbCalls = 0
    const webDeps = {
      ...makeDeps((_gw, _tok, _s, _id, thumb) => {
        if (!thumb) return dFull.promise
        return ++thumbCalls === 1 ? dThumb1.promise : dThumb2.promise
      }),
      readResultImage: () => undefined,
      saveResultImageWithToken: async (_sc, _sr, _k, _content, sig, tok) => {
        if (sig.aborted) return { status: 'invalidated', revoked: false }
        const check = rf.isResultImageRequestValid(tok)
        return check.valid ? { status: 'fallback' } : { status: 'invalidated', revoked: check.revoked }
      },
    }
    const sThumb1 = [], sFull = [], sThumb2 = []
    const c1 = new AbortController(), cFull = new AbortController(), c2 = new AbortController()
    const pThumb1 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, signal: c1.signal, onState: v => sThumb1.push(v), deps: webDeps })
    dThumb1.resolve(pngA)
    await pThumb1
    assert.ok(sThumb1.at(-1)?.uri?.startsWith('data:image/png;base64,'))

    const pFull = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, signal: cFull.signal, onState: v => sFull.push(v), deps: webDeps })
    const pThumb2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, signal: c2.signal, onState: v => sThumb2.push(v), deps: webDeps })

    // Full image returns 404 while newer thumb2 is in-flight (bumpOther=false -> cleared notification).
    dFull.reject(new ApiError('gone', 404))
    await pFull
    // Revoked Web Data URI must be removed immediately.
    assert.equal(sThumb1.at(-1)?.uri, undefined)
    assert.equal(sThumb1.at(-1)?.loading, true)

    // Newer thumb2 subsequently fails -> mounted thumb1 must show error, not revoked Data URI.
    dThumb2.reject(new ApiError('server error', 500))
    await pThumb2
    assert.equal(sThumb1.at(-1)?.uri, undefined)
    assert.ok(sThumb1.at(-1)?.error)
    c1.abort()
    cFull.abort()
    c2.abort()
  }

  // 5r. Full-image 503 arriving before thumbnail finishes must recover automatically once thumbnail saves to disk.
  {
    const id = 'img_full_503_before_thumb'
    const dThumb = deferred(), dFull = deferred()
    const sThumb = [], sFull = []
    const deps = makeDeps((_gw, _tok, _s, _id, thumb) => (thumb ? dThumb.promise : dFull.promise))
    const cThumb = new AbortController(), cFull = new AbortController()
    const pThumb = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, signal: cThumb.signal, onState: v => sThumb.push(v), deps })
    const pFull = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, signal: cFull.signal, onState: v => sFull.push(v), deps })

    // Full image hits 503 first while thumbnail is still downloading.
    dFull.reject(new ApiError('offline', 503))
    await pFull
    assert.equal(sFull.at(-1)?.uri, undefined)
    assert.equal(sFull.at(-1)?.error, '暂时无法连接图片来源')

    // Thumbnail subsequently completes and saves to disk -> open full-image preview recovers to cached thumbnail.
    dThumb.resolve(pngA)
    await pThumb
    const thumbURI = sThumb.at(-1)?.uri
    assert.ok(thumbURI && fsState.files.has(thumbURI))
    assert.equal(sFull.at(-1)?.uri, thumbURI)
    assert.equal(sFull.at(-1)?.offline, true)
    assert.equal(sFull.at(-1)?.error, '仅有缩略图，原图需要源机在线')
    cThumb.abort()
    cFull.abort()
  }

  // 5s. 128 MiB cache eviction deleting cached thumbnail A must clear open full-image 503 preview holding A.
  {
    const idA = 'img_evict_preview_A'
    const thumbKeyA = resultImageCacheKey(idA, true)
    const uriA = await rf.saveResultImage(scope, sessStr, thumbKeyA, pngA, new AbortController().signal)
    assert.ok(uriA && fsState.files.has(uriA))
    // Mark uriA as old and large enough that saving one more image exceeds the 128 MiB cache budget.
    const entryA = fsState.files.get(uriA)
    entryA.size = 128 * 1024 * 1024
    entryA.mtime = 1

    const sFull = []
    let fullTok
    const baseDeps = makeDeps(async (_gw, _tok, _s, reqId, thumb) => {
      if (reqId === idA && !thumb) throw new ApiError('offline', 503)
      return pngB
    })
    const deps = {
      ...baseDeps,
      beginResultImageRequest: (...args) => {
        const tok = rf.beginResultImageRequest(...args)
        if (args[2] === idA && args[3] === false) fullTok = tok
        return tok
      },
    }
    const cFull = new AbortController(), cOther = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idA, thumbnail: false, signal: cFull.signal, onState: v => sFull.push(v), deps })
    assert.equal(sFull.at(-1)?.uri, uriA)
    assert.equal(sFull.at(-1)?.offline, true)

    // Saving an unrelated image triggers eviction of uriA.
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_evict_trigger_B', thumbnail: true, signal: cOther.signal, onState: () => {}, deps })
    assert.equal(fsState.files.has(uriA), false)
    assert.equal(sFull.at(-1)?.uri, undefined)
    assert.equal(sFull.at(-1)?.error, '暂时无法连接图片来源')
    assert.equal(rf.getResultImageSlotOutcome(fullTok), undefined)
    cFull.abort()
    cOther.abort()
  }

  // 5t. Real Web adapter: already-displayed Web thumbnail Data URI is used as 503 fallback when full image opens later, and released on unmount.
  {
    const rfWeb = await import(webFilesMod)
    const id = 'web_mounted_thumb_503'
    const thumbKey = resultImageCacheKey(id, true)
    const webDeps = {
      fetchAttachment: async (_gw, _tok, _s, _id, thumb) => {
        if (!thumb) throw new ApiError('offline', 503)
        return pngA
      },
      purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
      readResultImage: rfWeb.readResultImage,
      beginResultImageRequest: rfWeb.beginResultImageRequest,
      finishResultImageRequest: rfWeb.finishResultImageRequest,
      hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
      isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
      isResultImageRequestValid: rfWeb.isResultImageRequestValid,
      saveResultImageWithToken: rfWeb.saveResultImageWithToken,
      revokeResultImage: rfWeb.revokeResultImage,
      recordResultImageSuccess: rfWeb.recordResultImageSuccess,
      recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
      getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
      subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
      subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
    }
    const sThumb = [], sFull = []
    const cThumb = new AbortController(), cFull = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, signal: cThumb.signal, onState: v => sThumb.push(v), deps: webDeps })
    const thumbDataURI = sThumb.at(-1)?.uri
    assert.ok(thumbDataURI?.startsWith('data:image/png;base64,'))

    // User opens full image after thumbnail is already mounted -> full hits 503 -> falls back to mounted Web thumbnail.
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, signal: cFull.signal, onState: v => sFull.push(v), deps: webDeps })
    assert.equal(sFull.at(-1)?.uri, thumbDataURI)
    assert.equal(sFull.at(-1)?.offline, true)
    assert.equal(sFull.at(-1)?.error, '仅有缩略图，原图需要源机在线')

    // Once both unmount, the thumbnail Data URI is freed.
    cFull.abort()
    cThumb.abort()
    assert.equal(rfWeb.readResultImage(scope, sessStr, thumbKey), undefined)
  }

  // 5u. Image evicted by another write in the microtask gap after saveResultImageWithToken must never publish the deleted URI.
  {
    const id1 = 'img_evict_before_publish_1'
    const id2 = 'img_evict_before_publish_2'
    const s1 = []
    const baseDeps = makeDeps(async (_gw, _tok, _s, reqId) => (reqId === id1 ? pngA : pngB))
    let triggered = false
    const deps = {
      ...baseDeps,
      async saveResultImageWithToken(sc, sr, k, content, sig, tok) {
        const res = await baseDeps.saveResultImageWithToken(sc, sr, k, content, sig, tok)
        if (tok.id === id1 && res.status === 'saved' && !triggered) {
          triggered = true
          // Mark id1 as old and 128 MiB, then save id2 before id1's loadResultImage resumes.
          const e1 = fsState.files.get(res.uri)
          e1.size = 128 * 1024 * 1024
          e1.mtime = 1
          const c2 = new AbortController()
          await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: id2, thumbnail: true, signal: c2.signal, onState: () => {}, deps: baseDeps })
          c2.abort()
          assert.equal(fsState.files.has(res.uri), false)
        }
        return res
      },
    }
    const c1 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: id1, thumbnail: true, signal: c1.signal, onState: v => s1.push(v), deps })
    assert.equal(s1.some(v => Boolean(v.uri)), false)
    assert.equal(s1.at(-1)?.error, '图片不可用')
    c1.abort()
  }

  // 5v. Offline cached view (online=false) must subscribe to eviction notifications when HTTP downloads another image and evicts it.
  {
    const idA = 'img_offline_cached_evict_A'
    const keyA = resultImageCacheKey(idA, true)
    const uriA = await rf.saveResultImage(scope, sessStr, keyA, pngA, new AbortController().signal)
    assert.ok(uriA && fsState.files.has(uriA))
    const entryA = fsState.files.get(uriA)
    entryA.size = 128 * 1024 * 1024
    entryA.mtime = 1

    const sOffline = []
    const deps = makeDeps(async () => pngB)
    const cOffline = new AbortController(), cOther = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idA, thumbnail: true, online: false, signal: cOffline.signal, onState: v => sOffline.push(v), deps })
    assert.equal(sOffline.at(-1)?.uri, uriA)
    assert.equal(sOffline.at(-1)?.offline, true)

    // While WebSocket is still offline (online=false), an uncached image downloads over HTTP and evicts uriA.
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: 'img_offline_http_B', thumbnail: true, online: false, signal: cOther.signal, onState: () => {}, deps })
    assert.equal(fsState.files.has(uriA), false)
    assert.equal(sOffline.at(-1)?.uri, undefined)
    assert.equal(sOffline.at(-1)?.error, '图片不可用')
    cOffline.abort()
    cOther.abort()
  }

  // 5w. Offline full-image view adopting a 503 thumbnail fallback from another full view must subscribe to previewKey and update when thumbnail A is replaced by B.
  {
    const id = 'img_offline_full_adopts_preview_503'
    const fullKey = resultImageCacheKey(id, false)
    const thumbKey = resultImageCacheKey(id, true)
    const uriFull = await rf.saveResultImage(scope, sessStr, fullKey, pngA, new AbortController().signal)
    const uriThumbA = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(uriFull && fsState.files.has(uriFull))
    assert.ok(uriThumbA && fsState.files.has(uriThumbA))

    const sOfflineFull = [], sFull2 = [], sThumbRefresh = []
    const deps = makeDeps(async (_gw, _tok, _s, _id, thumb) => {
      if (!thumb) throw new ApiError('offline', 503)
      return pngB
    })
    const cOff = new AbortController(), cF2 = new AbortController(), cT = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: false, signal: cOff.signal, onState: v => sOfflineFull.push(v), deps })
    assert.equal(sOfflineFull.at(-1)?.uri, uriFull)

    // Full cache file disappears (e.g. deleted/evicted), then another full view gets 503 and publishes thumbA.
    fsState.files.delete(uriFull)
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cF2.signal, onState: v => sFull2.push(v), deps })
    assert.equal(sFull2.at(-1)?.uri, uriThumbA)
    assert.equal(sOfflineFull.at(-1)?.uri, uriThumbA)

    // Thumbnail refreshes with pngB and deletes uriThumbA -> offline full view must switch to live uriThumbB.
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cT.signal, onState: v => sThumbRefresh.push(v), deps })
    const uriThumbB = sThumbRefresh.at(-1)?.uri
    assert.ok(uriThumbB && uriThumbB !== uriThumbA)
    assert.equal(fsState.files.has(uriThumbA), false)
    assert.equal(sOfflineFull.at(-1)?.uri, uriThumbB)
    cOff.abort()
    cF2.abort()
    cT.abort()
  }

  // 5x. Real Web adapter: preview transitioning from 503 thumbnail fallback to full image must drop its previewKey subscription so unmounting thumbnail frees its Data URI immediately.
  {
    const rfWeb = await import(webFilesMod)
    const id = 'web_preview_to_full_release'
    const thumbKey = resultImageCacheKey(id, true)
    let fullCalls = 0
    const webDeps = {
      fetchAttachment: async (_gw, _tok, _s, _id, thumb) => {
        if (thumb) return pngA
        if (++fullCalls === 1) throw new ApiError('offline', 503)
        return pngB
      },
      purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
      readResultImage: rfWeb.readResultImage,
      beginResultImageRequest: rfWeb.beginResultImageRequest,
      finishResultImageRequest: rfWeb.finishResultImageRequest,
      hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
      isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
      isResultImageRequestValid: rfWeb.isResultImageRequestValid,
      saveResultImageWithToken: rfWeb.saveResultImageWithToken,
      revokeResultImage: rfWeb.revokeResultImage,
      recordResultImageSuccess: rfWeb.recordResultImageSuccess,
      recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
      getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
      subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
      subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
    }
    const sThumb = [], sFullA = [], sFullB = []
    const cThumb = new AbortController(), cFullA = new AbortController(), cFullB = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, signal: cThumb.signal, onState: v => sThumb.push(v), deps: webDeps })
    const thumbURI = sThumb.at(-1)?.uri
    assert.ok(thumbURI?.startsWith('data:image/png;base64,'))

    // Preview A gets 503 and falls back to Web thumbnail.
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, signal: cFullA.signal, onState: v => sFullA.push(v), deps: webDeps })
    assert.equal(sFullA.at(-1)?.uri, thumbURI)

    // Preview B succeeds with full image -> Preview A switches to full image and drops previewKey subscription.
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, signal: cFullB.signal, onState: v => sFullB.push(v), deps: webDeps })
    const fullURI = sFullB.at(-1)?.uri
    assert.ok(fullURI?.startsWith('data:image/png;base64,') && fullURI !== thumbURI)
    assert.equal(sFullA.at(-1)?.uri, fullURI)

    // Unmount thumbnail while Preview A & B remain open -> thumbnail Data URI must be freed immediately.
    cThumb.abort()
    assert.equal(rfWeb.readResultImage(scope, sessStr, thumbKey), undefined)
    cFullA.abort()
    cFullB.abort()
  }

  // 5y. Offline view receiving a 503 thumbnail notification BEFORE its init microtask resumes must not overwrite the adopted thumbnail or drop preview subscription.
  {
    const id = 'img_offline_init_race_503'
    const fullKey = resultImageCacheKey(id, false)
    const thumbKey = resultImageCacheKey(id, true)
    const uriFull = await rf.saveResultImage(scope, sessStr, fullKey, pngA, new AbortController().signal)
    const uriThumbA = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(uriFull && fsState.files.has(uriFull))
    assert.ok(uriThumbA && fsState.files.has(uriThumbA))

    const sOffline = [], sThumb2 = []
    const baseDeps = makeDeps(async (_gw, _tok, _s, _id, thumb) => {
      if (!thumb) throw new ApiError('offline', 503)
      return pngB
    })
    let injectedSync = false
    const deps = {
      ...baseDeps,
      subscribeResultImageSlotKey(sc, sr, key, sig, listener) {
        const unsub = baseDeps.subscribeResultImageSlotKey(sc, sr, key, sig, listener)
        if (key === fullKey && !injectedSync) {
          injectedSync = true
          // Fire the 503 thumbnail-fallback outcome synchronously BEFORE loadResultImage's
          // `await Promise.resolve()` resumes so receivedNotification is deterministically exercised.
          listener({ uri: uriThumbA, offline: true, error: '仅有缩略图，原图需要源机在线', previewFallback: true })
        }
        return unsub
      },
    }
    const cOff = new AbortController(), cT2 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: false, signal: cOff.signal, onState: v => sOffline.push(v), deps })
    assert.equal(injectedSync, true)
    // Init microtask must NOT overwrite the adopted thumbnail fallback with stale uriFull.
    assert.equal(sOffline.at(-1)?.uri, uriThumbA)
    assert.equal(sOffline.at(-1)?.offline, true)
    assert.equal(sOffline.at(-1)?.error, '仅有缩略图，原图需要源机在线')

    // Subsequent thumbnail refresh replaces uriThumbA with uriThumbB -> offline view must still update.
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cT2.signal, onState: v => sThumb2.push(v), deps: baseDeps })
    const uriThumbB = sThumb2.at(-1)?.uri
    assert.ok(uriThumbB && uriThumbB !== uriThumbA)
    assert.equal(sOffline.at(-1)?.uri, uriThumbB)
    cOff.abort()
    cT2.abort()
  }

  // 5z. During WebSocket reconnect (online false -> true), a 403 session purge from another attachment while HTTP is in-flight must immediately clear the retained cached URI.
  {
    const idA = 'img_reconnect_purge_A'
    const idB = 'img_reconnect_purge_B'
    const keyA = resultImageCacheKey(idA, true)
    const uriA = await rf.saveResultImage(scope, sessStr, keyA, pngA, new AbortController().signal)
    assert.ok(uriA && fsState.files.has(uriA))

    // Simulate useResultImage's retained state across online: false -> true.
    let hookState = { loading: true }
    const setHook = v => { hookState = v }
    const dFetchA = deferred()
    let fetchACount = 0
    const deps = makeDeps((_gw, _tok, _s, reqId) => {
      if (reqId === idA) {
        fetchACount++
        return dFetchA.promise
      }
      return Promise.reject(new ApiError('forbidden', 403))
    })

    // Step 1: offline view renders cached uriA.
    const cOff = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idA, thumbnail: true, online: false, signal: cOff.signal, onState: setHook, deps })
    assert.equal(hookState.uri, uriA)

    // Step 2: WS reconnects (aborts offline effect, starts online load while hookState still holds uriA).
    cOff.abort()
    const cOn = new AbortController()
    const pOnlineA = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idA, thumbnail: true, online: true, signal: cOn.signal, onState: setHook, deps })

    // Step 3: While idA's HTTP fetch is still pending, idB gets 403 and purges the session cache.
    const cB = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idB, thumbnail: true, online: true, signal: cB.signal, onState: () => {}, deps })
    assert.equal(fsState.files.has(uriA), false)
    // Retained uriA must be cleared IMMEDIATELY even before idA's fetch settles.
    assert.equal(hookState.uri, undefined)
    assert.ok(hookState.error)

    // Step 4: Late resolution of idA's HTTP fetch must not resurrect uriA or trigger a retry loop.
    dFetchA.resolve(pngA)
    await pOnlineA
    assert.equal(hookState.uri, undefined)
    assert.ok(hookState.error)
    assert.equal(fetchACount, 1)
    cOn.abort()
    cB.abort()
  }

  // 5aa. During reconnect, a 403 session purge while saveResultImageWithToken is awaiting async disk write must immediately clear the retained URI before the write completes.
  {
    const idA = 'img_reconnect_save_purge_A'
    const idB = 'img_reconnect_save_purge_B'
    const keyA = resultImageCacheKey(idA, true)
    const uriA = await rf.saveResultImage(scope, sessStr, keyA, pngA, new AbortController().signal)
    assert.ok(uriA && fsState.files.has(uriA))

    let hookState = { loading: true }
    const setHook = v => { hookState = v }
    const deps = makeDeps(async (_gw, _tok, _s, reqId) => {
      if (reqId === idA) return pngB
      throw new ApiError('forbidden', 403)
    })

    const cOff = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idA, thumbnail: true, online: false, signal: cOff.signal, onState: setHook, deps })
    assert.equal(hookState.uri, uriA)
    cOff.abort()

    fsState.setDeferWrites(true)
    const cOn = new AbortController()
    const cB = new AbortController()
    try {
      const pOnlineA = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idA, thumbnail: true, online: true, signal: cOn.signal, onState: setHook, deps })
      // Wait for fetchAttachment(200) to finish and enter deferred disk write.
      for (let i = 0; i < 10 && fsState.pendingWrites.length === 0; i++) {
        await Promise.resolve()
      }
      assert.equal(fsState.pendingWrites.length, 1)

      // While disk write is pending, idB gets 403 -> purgeResults clears uriA immediately.
      await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idB, thumbnail: true, online: true, signal: cB.signal, onState: () => {}, deps })
      assert.equal(fsState.files.has(uriA), false)
      assert.equal(hookState.uri, undefined)
      assert.ok(hookState.error)

      // Release deferred disk write -> invalidated write must not resurrect uriA or publish pngB.
      while (fsState.pendingWrites.length) fsState.pendingWrites.shift().release()
      await pOnlineA
      assert.equal(hookState.uri, undefined)
      assert.ok(hookState.error)
    } finally {
      fsState.setDeferWrites(false)
      while (fsState.pendingWrites.length) fsState.pendingWrites.shift().release()
      cOn.abort()
      cB.abort()
    }
  }

  // 5ab. Real Web adapter: full-image view retaining a Data URI during reconnect must clear it immediately when a sibling thumbnail 404 clears the full slot.
  {
    const rfWeb = await import(webFilesMod)
    const id = 'web_reconnect_full_cleared_by_thumb_404'
    let fullCalls = 0
    const dThumb = deferred()
    const dFull2 = deferred()
    const webDeps = {
      fetchAttachment: (_gw, _tok, _s, _id, thumb) => {
        if (thumb) return dThumb.promise
        fullCalls++
        if (fullCalls === 1) return Promise.resolve(pngA)
        return dFull2.promise
      },
      purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
      readResultImage: rfWeb.readResultImage,
      beginResultImageRequest: rfWeb.beginResultImageRequest,
      finishResultImageRequest: rfWeb.finishResultImageRequest,
      hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
      isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
      isResultImageRequestValid: rfWeb.isResultImageRequestValid,
      saveResultImageWithToken: rfWeb.saveResultImageWithToken,
      revokeResultImage: rfWeb.revokeResultImage,
      recordResultImageSuccess: rfWeb.recordResultImageSuccess,
      recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
      getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
      subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
      subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
    }

    let hookState = { loading: true }
    const setHook = v => { hookState = v }
    const c1 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: c1.signal, onState: setHook, deps: webDeps })
    const initialDataUri = hookState.uri
    assert.ok(initialDataUri?.startsWith('data:image/png;base64,'))

    // Start older sibling thumbnail request first, then reconnect newer full request while hookState retains initialDataUri.
    c1.abort()
    const cThumb = new AbortController()
    const pThumb = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb.signal, onState: () => {}, deps: webDeps })
    const c2 = new AbortController()
    const pFull2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: c2.signal, onState: setHook, deps: webDeps })

    // Older sibling thumbnail hits 404 while newer full request is in flight -> full slot receives { cleared: true }.
    dThumb.reject(new ApiError('gone', 404))
    await pThumb
    // Retained Web full Data URI must be cleared immediately while newer full request is still pending.
    assert.equal(hookState.uri, undefined)
    assert.equal(hookState.loading, true)

    dFull2.reject(new ApiError('gone', 404))
    await pFull2
    assert.equal(hookState.uri, undefined)
    assert.ok(hookState.error)
    c2.abort()
    cThumb.abort()
  }

  // 5ac. Reconnecting full-image view with a valid cached full file must NOT be cleared to loading when another view refreshes the thumbnail.
  {
    const id = 'img_reconnect_full_ignores_thumb_refresh'
    const fullKey = resultImageCacheKey(id, false)
    const thumbKey = resultImageCacheKey(id, true)
    const uriFull = await rf.saveResultImage(scope, sessStr, fullKey, pngA, new AbortController().signal)
    const uriThumbA = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(uriFull && fsState.files.has(uriFull))
    assert.ok(uriThumbA && fsState.files.has(uriThumbA))

    let hookState = { loading: true }
    const transitions = []
    const setHook = v => { hookState = v; transitions.push(v) }
    const dFull = deferred()
    const deps = makeDeps((_gw, _tok, _s, _id, thumb) => {
      if (thumb) return Promise.resolve(pngB)
      return dFull.promise
    })

    // Step 1: offline full view displays cached uriFull.
    const cOff = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: false, signal: cOff.signal, onState: setHook, deps })
    assert.equal(hookState.uri, uriFull)
    cOff.abort()

    // Step 2: WS reconnects (hookState retains uriFull while full request is pending).
    const beforeTransitions = transitions.length
    const cOn = new AbortController()
    const pFull = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cOn.signal, onState: setHook, deps })

    // Step 3: Another view refreshes thumbnail (uriThumbA -> uriThumbB).
    const cThumb = new AbortController()
    const sThumb = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb.signal, onState: v => sThumb.push(v), deps })
    assert.ok(sThumb.at(-1)?.uri && sThumb.at(-1)?.uri !== uriThumbA)
    assert.equal(fsState.files.has(uriFull), true)
    // Full-image view must keep displaying uriFull and must NOT have been cleared to loading.
    assert.equal(hookState.uri, uriFull)
    assert.equal(transitions.length, beforeTransitions)

    dFull.resolve(pngA)
    await pFull
    assert.equal(hookState.uri, uriFull)
    cOn.abort()
    cThumb.abort()
  }

  // 5ad. Real Web adapter: reconnecting full-image view displaying a Data URI must NOT be cleared to loading when a mounted thumbnail refreshes.
  {
    const rfWeb = await import(webFilesMod)
    const id = 'web_reconnect_full_ignores_thumb_refresh'
    let fullCalls = 0
    let thumbCalls = 0
    const dFull2 = deferred()
    const webDeps = {
      fetchAttachment: (_gw, _tok, _s, _id, thumb) => {
        if (thumb) return Promise.resolve(++thumbCalls === 1 ? pngA : pngB)
        if (++fullCalls === 1) return Promise.resolve(pngA)
        return dFull2.promise
      },
      purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
      readResultImage: rfWeb.readResultImage,
      beginResultImageRequest: rfWeb.beginResultImageRequest,
      finishResultImageRequest: rfWeb.finishResultImageRequest,
      hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
      isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
      isResultImageRequestValid: rfWeb.isResultImageRequestValid,
      saveResultImageWithToken: rfWeb.saveResultImageWithToken,
      revokeResultImage: rfWeb.revokeResultImage,
      recordResultImageSuccess: rfWeb.recordResultImageSuccess,
      recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
      getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
      subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
      subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
      wasResultImagePreviewFallback: rfWeb.wasResultImagePreviewFallback,
    }

    // Step 1: mount Web thumbnail (stored in slotDataUris) and open Web full image (Data URI not in slotDataUris).
    const cThumb1 = new AbortController()
    const sThumb1 = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb1.signal, onState: v => sThumb1.push(v), deps: webDeps })
    const initialThumbUri = sThumb1.at(-1)?.uri
    assert.ok(initialThumbUri?.startsWith('data:image/png;base64,'))

    let hookState = { loading: true }
    const transitions = []
    const setHook = v => { hookState = v; transitions.push(v) }
    const cFull1 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cFull1.signal, onState: setHook, deps: webDeps })
    const initialFullUri = hookState.uri
    assert.ok(initialFullUri?.startsWith('data:image/png;base64,'))

    // Step 2: WS reconnect starts pending full request while hookState retains initialFullUri.
    cFull1.abort()
    const beforeTransitions = transitions.length
    const cFull2 = new AbortController()
    const pFull2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cFull2.signal, onState: setHook, deps: webDeps })

    // Step 3: thumbnail refreshes (pngA -> pngB) while full request is still pending.
    const cThumb2 = new AbortController()
    const sThumb2 = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb2.signal, onState: v => sThumb2.push(v), deps: webDeps })
    assert.ok(sThumb2.at(-1)?.uri && sThumb2.at(-1)?.uri !== initialThumbUri)
    assert.equal(sThumb1.at(-1)?.uri, sThumb2.at(-1)?.uri)
    // Displayed Web full-image Data URI must remain visible (NOT cleared to loading).
    assert.equal(hookState.uri, initialFullUri)
    assert.equal(transitions.length, beforeTransitions)

    // Step 4: full request finishes with pngB -> updates cleanly.
    dFull2.resolve(pngB)
    await pFull2
    assert.ok(hookState.uri?.startsWith('data:image/png;base64,') && hookState.uri !== initialFullUri)
    cFull2.abort()
    cThumb1.abort()
    cThumb2.abort()
  }

  // 5ae. Real Web adapter: lightbox displaying a 503 thumbnail fallback during reconnect must update immediately when thumbnail refreshes (thumbA -> thumbB).
  {
    const rfWeb = await import(webFilesMod)
    const id = 'web_reconnect_preview_fallback_updates'
    let thumbCalls = 0
    let fullCalls = 0
    const dFull2 = deferred()
    const webDeps = {
      fetchAttachment: (_gw, _tok, _s, _id, thumb) => {
        if (thumb) return Promise.resolve(++thumbCalls === 1 ? pngA : pngB)
        if (++fullCalls === 1) return Promise.reject(new ApiError('offline', 503))
        return dFull2.promise
      },
      purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
      readResultImage: rfWeb.readResultImage,
      beginResultImageRequest: rfWeb.beginResultImageRequest,
      finishResultImageRequest: rfWeb.finishResultImageRequest,
      hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
      isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
      isResultImageRequestValid: rfWeb.isResultImageRequestValid,
      saveResultImageWithToken: rfWeb.saveResultImageWithToken,
      revokeResultImage: rfWeb.revokeResultImage,
      recordResultImageSuccess: rfWeb.recordResultImageSuccess,
      recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
      getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
      subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
      subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
      wasResultImagePreviewFallback: rfWeb.wasResultImagePreviewFallback,
    }

    // Step 1: inline thumbnail displays thumbA; lightbox hits 503 and falls back to thumbA.
    const cThumb1 = new AbortController()
    const sThumb1 = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb1.signal, onState: v => sThumb1.push(v), deps: webDeps })
    const thumbAUri = sThumb1.at(-1)?.uri
    assert.ok(thumbAUri?.startsWith('data:image/png;base64,'))

    let lightboxState = { loading: true }
    const setLightbox = v => { lightboxState = v }
    const cFull1 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cFull1.signal, onState: setLightbox, deps: webDeps })
    assert.equal(lightboxState.uri, thumbAUri)
    assert.equal(lightboxState.previewFallback, true)

    // Step 2: WS reconnects while lightbox retains thumbA and pending full request runs.
    cFull1.abort()
    const cFull2 = new AbortController()
    const pFull2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cFull2.signal, onState: setLightbox, deps: webDeps })

    // Step 3: thumbnail refreshes thumbA -> thumbB while full request is still pending.
    const cThumb2 = new AbortController()
    const sThumb2 = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb2.signal, onState: v => sThumb2.push(v), deps: webDeps })
    const thumbBUri = sThumb2.at(-1)?.uri
    assert.ok(thumbBUri && thumbBUri !== thumbAUri)
    // Lightbox displaying thumbnail fallback must immediately switch to thumbB.
    assert.equal(lightboxState.uri, thumbBUri)
    assert.equal(lightboxState.previewFallback, true)

    // Step 4: full request resolves with pngB -> lightbox transitions to full image (no longer previewFallback).
    dFull2.resolve(pngB)
    await pFull2
    assert.equal(lightboxState.uri, thumbBUri)
    assert.equal(lightboxState.previewFallback, undefined)
    cFull2.abort()
    cThumb1.abort()
    cThumb2.abort()
  }

  // 5af. Real Web adapter: simultaneous online-toggle restarts across mounted inline thumbnail and lightbox must NOT evict the thumbnail Data URI before replacement 503 loads read it, and must still free it on unmount.
  {
    const rfWeb = await import(webFilesMod)
    const id = 'web_online_toggle_preserves_mounted_thumb'
    const thumbKey = resultImageCacheKey(id, true)
    let thumbCalls = 0
    let fullCalls = 0
    const webDeps = {
      fetchAttachment: async (_gw, _tok, _s, _id, thumb) => {
        if (thumb) {
          if (++thumbCalls === 1) return pngA
          throw new ApiError('offline', 503)
        }
        if (++fullCalls <= 2) throw new ApiError('offline', 503)
        return pngB
      },
      purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
      readResultImage: rfWeb.readResultImage,
      beginResultImageRequest: rfWeb.beginResultImageRequest,
      finishResultImageRequest: rfWeb.finishResultImageRequest,
      hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
      isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
      isResultImageRequestValid: rfWeb.isResultImageRequestValid,
      saveResultImageWithToken: rfWeb.saveResultImageWithToken,
      revokeResultImage: rfWeb.revokeResultImage,
      recordResultImageSuccess: rfWeb.recordResultImageSuccess,
      recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
      getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
      subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
      subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
      wasResultImagePreviewFallback: rfWeb.wasResultImagePreviewFallback,
    }

    // Mount-scoped retention matching useResultImage's mount effect.
    const releaseThumbMount = rfWeb.retainResultImageSlot(scope, sessStr, thumbKey)
    let releaseLightboxPreviewMount = () => {}

    const cThumb1 = new AbortController()
    const sThumb1 = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb1.signal, onState: v => sThumb1.push(v), deps: webDeps })
    const thumbAUri = sThumb1.at(-1)?.uri
    assert.ok(thumbAUri?.startsWith('data:image/png;base64,'))

    const cFull1 = new AbortController()
    const sFull1 = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cFull1.signal, onState: v => sFull1.push(v), deps: webDeps })
    assert.equal(sFull1.at(-1)?.uri, thumbAUri)
    assert.equal(sFull1.at(-1)?.previewFallback, true)
    releaseLightboxPreviewMount = rfWeb.retainResultImageSlot(scope, sessStr, thumbKey)

    // React commit when `online` changes: BOTH old effects abort BEFORE either new effect runs.
    cThumb1.abort()
    cFull1.abort()
    // Thumbnail Data URI must still be alive because both views remain mounted.
    assert.equal(rfWeb.readResultImage(scope, sessStr, thumbKey), thumbAUri)

    // Replacement loads both hit 503 -> both mounted views preserve thumbAUri.
    const cThumb2 = new AbortController(), cFull2 = new AbortController()
    const sThumb2 = [], sFull2 = []
    await Promise.all([
      loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb2.signal, onState: v => sThumb2.push(v), deps: webDeps }),
      loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback: true, signal: cFull2.signal, onState: v => sFull2.push(v), deps: webDeps }),
    ])
    assert.equal(sThumb2.at(-1)?.uri, thumbAUri)
    assert.equal(sFull2.at(-1)?.uri, thumbAUri)
    assert.equal(sFull2.at(-1)?.previewFallback, true)

    // Lightbox loads full image -> drops previewFallback retention; inline thumbnail unmounts -> Data URI freed immediately.
    cFull2.abort()
    const cFull3 = new AbortController()
    const sFull3 = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback: true, signal: cFull3.signal, onState: v => sFull3.push(v), deps: webDeps })
    assert.ok(sFull3.at(-1)?.uri && sFull3.at(-1)?.uri !== thumbAUri)
    assert.equal(sFull3.at(-1)?.previewFallback, undefined)
    releaseLightboxPreviewMount()

    cThumb2.abort()
    releaseThumbMount()
    assert.equal(rfWeb.readResultImage(scope, sessStr, thumbKey), undefined)
    cFull3.abort()
  }

  // 5ag. Real Web adapter: opening lightbox from TurnResultsModal (unmounting the sole ResultPicture thumbnail BEFORE PictureLightbox mounts) must keep thumbA available for 503 fallback and free it when the modal closes.
  {
    const rfWeb = await import(webFilesMod)
    const id = 'web_turn_results_modal_to_lightbox'
    const thumbKey = resultImageCacheKey(id, true)
    const webDeps = {
      fetchAttachment: async (_gw, _tok, _s, _id, thumb) => {
        if (thumb) return pngA
        throw new ApiError('offline', 503)
      },
      purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
      readResultImage: rfWeb.readResultImage,
      beginResultImageRequest: rfWeb.beginResultImageRequest,
      finishResultImageRequest: rfWeb.finishResultImageRequest,
      hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
      isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
      isResultImageRequestValid: rfWeb.isResultImageRequestValid,
      saveResultImageWithToken: rfWeb.saveResultImageWithToken,
      revokeResultImage: rfWeb.revokeResultImage,
      recordResultImageSuccess: rfWeb.recordResultImageSuccess,
      recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
      getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
      subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
      subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
      wasResultImagePreviewFallback: rfWeb.wasResultImagePreviewFallback,
    }

    // TurnResultsModal retains its summary thumbnail slots across home -> picture switches.
    const releaseModalThumb = rfWeb.retainResultImageSlot(scope, sessStr, thumbKey)
    const releaseResultPictureMount = rfWeb.retainResultImageSlot(scope, sessStr, thumbKey)
    const cThumb = new AbortController()
    const sThumb = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumb.signal, onState: v => sThumb.push(v), deps: webDeps })
    const thumbAUri = sThumb.at(-1)?.uri
    assert.ok(thumbAUri?.startsWith('data:image/png;base64,'))

    // User clicks thumbnail -> ResultPicture unmounts completely BEFORE PictureLightbox mounts.
    cThumb.abort()
    releaseResultPictureMount()
    assert.equal(rfWeb.readResultImage(scope, sessStr, thumbKey), thumbAUri)

    // PictureLightbox mounts (retaining thumbKey while loading/preview-fallback) and hits 503.
    const releaseLightboxMount = rfWeb.retainResultImageSlot(scope, sessStr, thumbKey)
    const cFull = new AbortController()
    const sFull = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cFull.signal, onState: v => sFull.push(v), deps: webDeps })
    assert.equal(sFull.at(-1)?.uri, thumbAUri)
    assert.equal(sFull.at(-1)?.previewFallback, true)

    // Closing TurnResultsModal unmounts both modal and lightbox -> thumbnail Data URI freed immediately.
    cFull.abort()
    releaseLightboxMount()
    releaseModalThumb()
    assert.equal(rfWeb.readResultImage(scope, sessStr, thumbKey), undefined)
  }

  // 5ah. Native cache adapter: during reconnect while full fetch is pending, evicting thumbA clears lightbox to loading, and a subsequent thumbnail refresh (thumbB) must immediately restore preview before full fetch settles.
  {
    const id = 'img_reconnect_evict_then_thumb_restore'
    const idEvictor = 'img_reconnect_evictor_big'
    const thumbKey = resultImageCacheKey(id, true)
    const uriThumbA = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(uriThumbA && fsState.files.has(uriThumbA))

    let fullCalls = 0
    const dFull2 = deferred()
    const deps = makeDeps((_gw, _tok, _s, reqId, thumb) => {
      if (reqId === idEvictor) return Promise.resolve(pngB)
      if (thumb) return Promise.resolve(pngB)
      if (++fullCalls === 1) return Promise.reject(new ApiError('offline', 503))
      return dFull2.promise
    })

    // Step 1: lightbox hits 503 and displays uriThumbA.
    let lightboxState = { loading: true }
    const setLightbox = v => { lightboxState = v }
    const cFull1 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, signal: cFull1.signal, onState: setLightbox, deps })
    assert.equal(lightboxState.uri, uriThumbA)
    assert.equal(lightboxState.previewFallback, true)

    // Step 2: WS reconnect starts pending full request while lightbox retains uriThumbA.
    cFull1.abort()
    const cFull2 = new AbortController()
    const pFull2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback: true, signal: cFull2.signal, onState: setLightbox, deps })

    // Step 3: cache eviction removes uriThumbA -> lightbox clears to loading.
    const entryA = fsState.files.get(uriThumbA)
    entryA.size = 128 * 1024 * 1024
    entryA.mtime = 1
    const cEvict = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idEvictor, thumbnail: true, online: true, signal: cEvict.signal, onState: () => {}, deps })
    assert.equal(fsState.files.has(uriThumbA), false)
    assert.equal(lightboxState.uri, undefined)
    assert.equal(lightboxState.loading, true)

    // Step 4: thumbnail refreshes and writes live uriThumbB to disk while full fetch is STILL pending -> lightbox must immediately restore preview to uriThumbB.
    const cThumbRefresh = new AbortController()
    const sThumbRefresh = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumbRefresh.signal, onState: v => sThumbRefresh.push(v), deps })
    const uriThumbB = sThumbRefresh.at(-1)?.uri
    assert.ok(uriThumbB && uriThumbB !== uriThumbA && fsState.files.has(uriThumbB))
    assert.equal(lightboxState.uri, uriThumbB)
    assert.equal(lightboxState.previewFallback, true)

    // Step 5: full fetch finally completes with pngA -> lightbox switches to full image.
    dFull2.resolve(pngA)
    await pFull2
    assert.ok(lightboxState.uri && lightboxState.uri !== uriThumbB)
    assert.equal(lightboxState.previewFallback, undefined)
    cFull2.abort()
    cEvict.abort()
    cThumbRefresh.abort()
  }

  // 5ai. Real Web adapter: incremental TurnResultsModal retention preserves existing thumbnail B when summary refreshes from [A, B] to [A, B, C] while viewing A, so swiping to B with 503 still falls back to B.
  {
    const rfWeb = await import(webFilesMod)
    const idA = 'web_gallery_refresh_A'
    const idB = 'web_gallery_refresh_B'
    const idC = 'web_gallery_refresh_C'
    const keyB = resultImageCacheKey(idB, true)
    const webDeps = {
      fetchAttachment: async (_gw, _tok, _s, reqId, thumb) => {
        if (thumb) return reqId === idB ? pngB : pngA
        throw new ApiError('offline', 503)
      },
      purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
      readResultImage: rfWeb.readResultImage,
      beginResultImageRequest: rfWeb.beginResultImageRequest,
      finishResultImageRequest: rfWeb.finishResultImageRequest,
      hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
      isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
      isResultImageRequestValid: rfWeb.isResultImageRequestValid,
      saveResultImageWithToken: rfWeb.saveResultImageWithToken,
      revokeResultImage: rfWeb.revokeResultImage,
      recordResultImageSuccess: rfWeb.recordResultImageSuccess,
      recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
      getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
      subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
      subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
      wasResultImagePreviewFallback: rfWeb.wasResultImagePreviewFallback,
    }

    // Mirror TurnResultsModal's incremental retention map.
    const retained = new Map()
    const syncRetained = ids => {
      const desired = new Set(ids)
      for (const id of desired) {
        if (!retained.has(id)) retained.set(id, rfWeb.retainResultImageSlot(scope, sessStr, resultImageCacheKey(id, true)))
      }
      for (const [id, release] of [...retained.entries()]) {
        if (!desired.has(id)) {
          retained.delete(id)
          release()
        }
      }
    }

    syncRetained([idA, idB])
    const cThumbA = new AbortController(), cThumbB = new AbortController()
    const sThumbB = []
    await Promise.all([
      loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idA, thumbnail: true, online: true, signal: cThumbA.signal, onState: () => {}, deps: webDeps }),
      loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idB, thumbnail: true, online: true, signal: cThumbB.signal, onState: v => sThumbB.push(v), deps: webDeps }),
    ])
    const thumbBUri = sThumbB.at(-1)?.uri
    assert.ok(thumbBUri?.startsWith('data:image/png;base64,'))

    // User opens A in lightbox -> both ResultPicture thumbnails unmount.
    cThumbA.abort()
    cThumbB.abort()
    // Summary refreshes to add C -> incremental retention must NOT release B.
    syncRetained([idA, idB, idC])
    assert.equal(rfWeb.readResultImage(scope, sessStr, keyB), thumbBUri)

    // User swipes to B and hits 503 -> B's thumbnail Data URI is still available.
    const cFullB = new AbortController()
    const sFullB = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idB, thumbnail: false, online: true, signal: cFullB.signal, onState: v => sFullB.push(v), deps: webDeps })
    assert.equal(sFullB.at(-1)?.uri, thumbBUri)
    assert.equal(sFullB.at(-1)?.previewFallback, true)

    cFullB.abort()
    syncRetained([])
    assert.equal(rfWeb.readResultImage(scope, sessStr, keyB), undefined)
  }

  // 5aj. Native cache adapter: an extra online toggle AFTER thumbA eviction and BEFORE thumbB lands must preserve previewFallback so thumbB still restores immediately while full fetch is pending.
  {
    const id = 'img_reconnect_evict_extra_toggle_restore'
    const idEvictor = 'img_reconnect_evictor_big_2'
    const thumbKey = resultImageCacheKey(id, true)
    const uriThumbA = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(uriThumbA && fsState.files.has(uriThumbA))

    let fullCalls = 0
    const dFull2 = deferred()
    const dFull3 = deferred()
    const deps = makeDeps((_gw, _tok, _s, reqId, thumb) => {
      if (reqId === idEvictor) return Promise.resolve(pngB)
      if (thumb) return Promise.resolve(pngB)
      fullCalls++
      if (fullCalls === 1) return Promise.reject(new ApiError('offline', 503))
      if (fullCalls === 2) return dFull2.promise
      return dFull3.promise
    })

    // Mirror useResultImage's retainedPreviewFallbackRef updated only from onState.
    let retainedPreviewFallback = false
    let lightboxState = { loading: true }
    const setLightbox = v => {
      retainedPreviewFallback = Boolean(v.previewFallback)
      lightboxState = v
    }

    // Step 1: lightbox hits 503 -> displays uriThumbA with previewFallback=true.
    const cFull1 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback, signal: cFull1.signal, onState: setLightbox, deps })
    assert.equal(lightboxState.uri, uriThumbA)
    assert.equal(retainedPreviewFallback, true)

    // Step 2: Reconnect #1 starts while lightbox holds uriThumbA.
    cFull1.abort()
    const cFull2 = new AbortController()
    const pFull2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback, signal: cFull2.signal, onState: setLightbox, deps })

    // Step 3: Cache eviction removes uriThumbA -> clears to loading while keeping previewFallback=true.
    const entryA = fsState.files.get(uriThumbA)
    entryA.size = 128 * 1024 * 1024
    entryA.mtime = 1
    const cEvict = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idEvictor, thumbnail: true, online: true, signal: cEvict.signal, onState: () => {}, deps })
    assert.equal(fsState.files.has(uriThumbA), false)
    assert.equal(lightboxState.uri, undefined)
    assert.equal(lightboxState.loading, true)
    assert.equal(retainedPreviewFallback, true)

    // Step 4: Another online toggle occurs BEFORE thumbB arrives!
    cFull2.abort()
    const cFull3 = new AbortController()
    const pFull3 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback, signal: cFull3.signal, onState: setLightbox, deps })

    // Step 5: thumbB writes to disk while full fetch #3 is STILL pending -> lightbox must immediately restore preview to uriThumbB.
    const cThumbRefresh = new AbortController()
    const sThumbRefresh = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumbRefresh.signal, onState: v => sThumbRefresh.push(v), deps })
    const uriThumbB = sThumbRefresh.at(-1)?.uri
    assert.ok(uriThumbB && uriThumbB !== uriThumbA && fsState.files.has(uriThumbB))
    assert.equal(lightboxState.uri, uriThumbB)
    assert.equal(lightboxState.previewFallback, true)

    dFull2.resolve(pngA)
    await pFull2
    dFull3.resolve(pngA)
    await pFull3
    assert.ok(lightboxState.uri && lightboxState.uri !== uriThumbB)
    assert.equal(retainedPreviewFallback, false)
    cFull3.abort()
    cEvict.abort()
    cThumbRefresh.abort()
  }

  // 5ak. Native cache adapter: when thumbA is evicted AFTER a 503 preview-fallback settles and BEFORE reconnect, previewFallback must stay true so reconnect still restores thumbB immediately while full fetch is pending.
  {
    const id = 'img_post503_evict_before_reconnect_restore'
    const idEvictor = 'img_post503_evictor_big'
    const thumbKey = resultImageCacheKey(id, true)
    const uriThumbA = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(uriThumbA && fsState.files.has(uriThumbA))

    let fullCalls = 0
    const dFull2 = deferred()
    const deps = makeDeps((_gw, _tok, _s, reqId, thumb) => {
      if (reqId === idEvictor) return Promise.resolve(pngB)
      if (thumb) return Promise.resolve(pngB)
      if (++fullCalls === 1) return Promise.reject(new ApiError('offline', 503))
      return dFull2.promise
    })

    let retainedPreviewFallback = false
    let lightboxState = { loading: true }
    const setLightbox = v => {
      retainedPreviewFallback = Boolean(v.previewFallback)
      lightboxState = v
    }

    // Step 1: lightbox hits 503 and settles showing uriThumbA.
    const cFull1 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback, signal: cFull1.signal, onState: setLightbox, deps })
    assert.equal(lightboxState.uri, uriThumbA)
    assert.equal(retainedPreviewFallback, true)

    // Step 2: BEFORE reconnect, LRU cache eviction deletes uriThumbA while settled watchPreviewSlot is active.
    const entryA = fsState.files.get(uriThumbA)
    entryA.size = 128 * 1024 * 1024
    entryA.mtime = 1
    const cEvict = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idEvictor, thumbnail: true, online: true, signal: cEvict.signal, onState: () => {}, deps })
    assert.equal(fsState.files.has(uriThumbA), false)
    assert.equal(lightboxState.uri, undefined)
    assert.equal(lightboxState.error, '暂时无法连接图片来源')
    // Preview fallback capability must survive eviction so reconnect stays subscribed.
    assert.equal(retainedPreviewFallback, true)

    // Step 3: Reconnect starts pending full fetch with retainedPreviewFallback=true.
    cFull1.abort()
    const cFull2 = new AbortController()
    const pFull2 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback, signal: cFull2.signal, onState: setLightbox, deps })

    // Step 4: Thumbnail refreshes to live uriThumbB while full fetch #2 is still pending -> lightbox immediately shows uriThumbB.
    const cThumbRefresh = new AbortController()
    const sThumbRefresh = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumbRefresh.signal, onState: v => sThumbRefresh.push(v), deps })
    const uriThumbB = sThumbRefresh.at(-1)?.uri
    assert.ok(uriThumbB && uriThumbB !== uriThumbA && fsState.files.has(uriThumbB))
    assert.equal(lightboxState.uri, uriThumbB)
    assert.equal(lightboxState.previewFallback, true)

    dFull2.resolve(pngA)
    await pFull2
    assert.ok(lightboxState.uri && lightboxState.uri !== uriThumbB)
    assert.equal(retainedPreviewFallback, false)
    cFull2.abort()
    cEvict.abort()
    cThumbRefresh.abort()
  }

  // Round 73 Finding #2 (Native disk): 404 on (A, v2) must delete BOTH (A, v2)
  // and older (A, v1) disk files — even after an in-memory restart where v1 was
  // written in an earlier process — while keeping turn B's disk files intact.
  {
    const id = 'img_r73_disk_rev'
    const turnA = 'turn_r73_disk_a_001'
    const turnB = 'turn_r73_disk_b_002'
    const keyAV1 = resultImageCacheKey(id, false, turnA, 'v1')
    const keyAV1Thumb = resultImageCacheKey(id, true, turnA, 'v1')
    const keyBV1 = resultImageCacheKey(id, false, turnB, 'v1')
    const cSeed = new AbortController()
    const uriAV1 = await rf.saveResultImage(scope, sessStr, keyAV1, pngA, cSeed.signal)
    const uriAV1Thumb = await rf.saveResultImage(scope, sessStr, keyAV1Thumb, pngA, cSeed.signal)
    const uriBV1 = await rf.saveResultImage(scope, sessStr, keyBV1, pngB, cSeed.signal)
    assert.ok(uriAV1 && uriAV1Thumb && uriBV1)
    assert.equal(rf.readResultImage(scope, sessStr, keyAV1), uriAV1)
    assert.equal(rf.readResultImage(scope, sessStr, keyAV1Thumb), uriAV1Thumb)
    assert.equal(rf.readResultImage(scope, sessStr, keyBV1), uriBV1)

    // Round 74 Finding #1: Inject legacy pre-upgrade un-prefixed disk files for
    // (A, v1) full + thumb alongside the new prefixed files; cold-restart 404 on
    // (A, v2) must delete BOTH new prefixed AND legacy un-prefixed A/v1 files
    // while preserving B's prefixed file.
    const { uuid } = await import(expoMod)
    const sessDirURI = uriBV1.slice(0, uriBV1.lastIndexOf('/'))
    const legacyAV1FullURI = `${sessDirURI}/${uuid.v5(keyAV1, uuid.namespace.url)}-legacytag.png`
    const legacyAV1ThumbURI = `${sessDirURI}/${uuid.v5(keyAV1Thumb, uuid.namespace.url)}-legacytag.png`
    fsState.files.set(legacyAV1FullURI, { data: pngA.data, mtime: Date.now() })
    fsState.files.set(legacyAV1ThumbURI, { data: pngA.data, mtime: Date.now() })

    // Simulate process restart clearing in-memory slot registry without wiping disk cache.
    const stateRT = await import(stateMod)
    stateRT.activateResultImageScope('')
    stateRT.activateResultImageScope(scope)

    const deps = makeDeps(async () => { throw new ApiError('not found', 404) })
    const c404 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, turnID: turnA, version: 'v2', thumbnail: false, online: true, signal: c404.signal, onState: () => {}, deps })
    assert.equal(rf.readResultImage(scope, sessStr, keyAV1), undefined, '404 on (A, v2) must delete persisted (A, v1) full file across restart')
    assert.equal(rf.readResultImage(scope, sessStr, keyAV1Thumb), undefined, '404 on (A, v2) must delete persisted (A, v1) thumb file across restart')
    assert.equal(fsState.files.has(legacyAV1FullURI), false, '404 on (A, v2) must also delete legacy un-prefixed A/v1 full file')
    assert.equal(fsState.files.has(legacyAV1ThumbURI), false, '404 on (A, v2) must also delete legacy un-prefixed A/v1 thumb file')
    assert.equal(rf.readResultImage(scope, sessStr, keyBV1), uriBV1, '404 on turn A must NOT delete persisted turn B file')
    c404.abort()
    cSeed.abort()
  }

  // 5al. resolveGalleryTarget preserves lightbox position and upgrades target version in place when gallery updates an open image from v1 to v2.
  {
    const a = { id: 'img_A', name: 'a.png', version: 'v1' }
    const bV1 = { id: 'img_B', name: 'b.png', version: 'v1' }
    const bV2 = { id: 'img_B', name: 'b-updated.png', version: 'v2' }
    const c = { id: 'img_C', name: 'c.png', version: 'v1' }

    const initial = resolveGalleryTarget(bV1, [a, bV1, c])
    assert.equal(initial.index, 1)
    assert.equal(initial.items.length, 3)
    assert.deepEqual(initial.target, bV1)

    // Gallery pushes new version of B -> keeps index 1 (2/3), updates target to bV2 so useResultImage fetches v2.
    const updated = resolveGalleryTarget(bV1, [a, bV2, c])
    assert.equal(updated.index, 1)
    assert.equal(updated.items.length, 3)
    assert.deepEqual(updated.target, bV2)

    // If open image disappears from gallery, degrade cleanly to single-item [target] at index 0.
    const removed = resolveGalleryTarget(bV1, [a, c])
    assert.equal(removed.index, 0)
    assert.equal(removed.items.length, 1)
    assert.deepEqual(removed.target, bV1)
  }

  // 5am. Native cache adapter: after thumbA eviction, a second offline 503 with no cached thumb must preserve previewFallback so reconnect still restores thumbB immediately while full fetch is pending.
  {
    const id = 'img_evict_second_503_then_reconnect_restore'
    const idEvictor = 'img_evict_second_503_evictor'
    const thumbKey = resultImageCacheKey(id, true)
    const fullKey = resultImageCacheKey(id, false)
    const uriThumbA = await rf.saveResultImage(scope, sessStr, thumbKey, pngA, new AbortController().signal)
    assert.ok(uriThumbA && fsState.files.has(uriThumbA))

    let fullCalls = 0
    const dFull3 = deferred()
    const deps = makeDeps((_gw, _tok, _s, reqId, thumb) => {
      if (reqId === idEvictor) return Promise.resolve(pngB)
      if (thumb) return Promise.resolve(pngB)
      fullCalls++
      if (fullCalls <= 2) return Promise.reject(new ApiError('offline', 503))
      return dFull3.promise
    })

    let retainedPreviewFallback = false
    let lightboxState = { loading: true }
    const setLightbox = v => {
      retainedPreviewFallback = Boolean(v.previewFallback)
      lightboxState = v
    }

    // Step 1: full #1 hits 503 and falls back to thumbA.
    const cFull1 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback, signal: cFull1.signal, onState: setLightbox, deps })
    assert.equal(lightboxState.uri, uriThumbA)
    assert.equal(retainedPreviewFallback, true)

    // Step 2: LRU eviction deletes thumbA while settled.
    const entryA = fsState.files.get(uriThumbA)
    entryA.size = 128 * 1024 * 1024
    entryA.mtime = 1
    const cEvict = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id: idEvictor, thumbnail: true, online: true, signal: cEvict.signal, onState: () => {}, deps })
    assert.equal(fsState.files.has(uriThumbA), false)
    assert.equal(lightboxState.uri, undefined)
    assert.equal(retainedPreviewFallback, true)

    // Step 3: offline transition triggers full #2 -> second 503 with NO cached thumb on disk!
    cFull1.abort()
    const cFull2 = new AbortController()
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: false, retainedPreviewFallback, signal: cFull2.signal, onState: setLightbox, deps })
    assert.equal(lightboxState.uri, undefined)
    assert.equal(lightboxState.error, '暂时无法连接图片来源')
    assert.equal(lightboxState.previewFallback, true)
    assert.equal(retainedPreviewFallback, true)
    assert.equal(rf.wasResultImagePreviewFallback(scope, sessStr, fullKey), true)

    // Step 4: reconnect starts pending full #3; thumbB lands on disk while full #3 is still pending.
    cFull2.abort()
    const cFull3 = new AbortController()
    const pFull3 = loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: false, online: true, retainedPreviewFallback, signal: cFull3.signal, onState: setLightbox, deps })

    const cThumbRefresh = new AbortController()
    const sThumbRefresh = []
    await loadResultImage({ gateway: 'https://gw', token: 't', scope, session: sessRef, id, thumbnail: true, online: true, signal: cThumbRefresh.signal, onState: v => sThumbRefresh.push(v), deps })
    const uriThumbB = sThumbRefresh.at(-1)?.uri
    assert.ok(uriThumbB && uriThumbB !== uriThumbA && fsState.files.has(uriThumbB))
    assert.equal(lightboxState.uri, uriThumbB)
    assert.equal(lightboxState.previewFallback, true)

    // Step 5: full #3 finishes with full PNG -> transitions out of previewFallback.
    dFull3.resolve(pngA)
    await pFull3
    assert.ok(lightboxState.uri && lightboxState.uri !== uriThumbB)
    assert.equal(retainedPreviewFallback, false)
    assert.equal(rf.wasResultImagePreviewFallback(scope, sessStr, fullKey), false)
    cFull3.abort()
    cEvict.abort()
    cThumbRefresh.abort()
  }
})

test('TurnResults component keeps open lightbox in single-picture mode when gallery removes the open image, while still returning home on 404', async () => {
  const ts = await import('typescript')
  const turnResultsSrc = readFileSync(new URL('../src/components/TurnResults.tsx', import.meta.url), 'utf8')
  const js = ts.transpileModule(turnResultsSrc, {
    compilerOptions: {
      module: ts.ModuleKind.ESNext,
      target: ts.ScriptTarget.ES2022,
      jsx: ts.JsxEmit.ReactJSX,
    },
  }).outputText

  const moduleURL = code => 'data:text/javascript;base64,' + Buffer.from(code).toString('base64')
  const resultsURL = new URL('../src/lib/results.ts', import.meta.url).href
  const apiURL = new URL('../src/lib/api.ts', import.meta.url).href

  // Minimal deterministic React hook runtime to mount the real TurnResults.tsx component tree.
  const reactMod = moduleURL(`
    const hooksByNode = new Map()
    let currentNode = null
    let hookIndex = 0
    let stateUpdated = false
    const pendingEffects = []
    export const __resetRuntime = () => {
      for (const [, st] of hooksByNode) {
        for (const h of st.hooks) {
          if (h && h.kind === 'effect' && typeof h.cleanup === 'function') h.cleanup()
        }
      }
      hooksByNode.clear()
      pendingEffects.length = 0
    }
    export const __beginNode = key => {
      let node = hooksByNode.get(key)
      if (!node) {
        node = { hooks: [] }
        hooksByNode.set(key, node)
      }
      currentNode = node
      hookIndex = 0
      stateUpdated = false
    }
    export const __didUpdateDuringRender = () => stateUpdated
    export const __flushEffects = () => {
      while (pendingEffects.length) {
        const entry = pendingEffects.shift()
        if (typeof entry.cleanup === 'function') entry.cleanup()
        entry.cleanup = entry.fn()
      }
    }
    export const __pruneNodes = activeKeys => {
      for (const [k, st] of [...hooksByNode.entries()]) {
        if (!activeKeys.has(k)) {
          for (const h of st.hooks) {
            if (h && h.kind === 'effect' && typeof h.cleanup === 'function') h.cleanup()
          }
          hooksByNode.delete(k)
        }
      }
    }
    const depsChanged = (prev, next) => !prev || !next || prev.length !== next.length || prev.some((v, i) => !Object.is(v, next[i]))
    export function createContext(defaultValue) {
      return { __isContext: true, value: defaultValue, Provider: ({ value, children }) => ({ type: '__ctx', ctx: null, value, children }) }
    }
    export function useContext(ctx) { return ctx.value }
    export function useState(init) {
      const node = currentNode
      const idx = hookIndex++
      if (idx >= node.hooks.length) {
        node.hooks[idx] = { kind: 'state', value: typeof init === 'function' ? init() : init }
      }
      const slot = node.hooks[idx]
      const set = next => {
        const val = typeof next === 'function' ? next(slot.value) : next
        if (!Object.is(val, slot.value)) {
          slot.value = val
          stateUpdated = true
        }
      }
      return [slot.value, set]
    }
    export function useRef(init) {
      const node = currentNode
      const idx = hookIndex++
      if (idx >= node.hooks.length) node.hooks[idx] = { kind: 'ref', current: init }
      return node.hooks[idx]
    }
    export function useMemo(fn, deps) {
      const node = currentNode
      const idx = hookIndex++
      const prev = node.hooks[idx]
      if (!prev || depsChanged(prev.deps, deps)) {
        node.hooks[idx] = { kind: 'memo', deps, value: fn() }
      }
      return node.hooks[idx].value
    }
    export function useCallback(fn, deps) { return useMemo(() => fn, deps) }
    export function useEffect(fn, deps) {
      const node = currentNode
      const idx = hookIndex++
      const prev = node.hooks[idx]
      if (!prev || depsChanged(prev.deps, deps)) {
        const entry = prev || { kind: 'effect', cleanup: undefined }
        entry.deps = deps
        entry.fn = fn
        node.hooks[idx] = entry
        pendingEffects.push(entry)
      }
    }
  `)
  const jsxMod = moduleURL(`
    export const Fragment = Symbol('Fragment')
    export const jsx = (type, props, key) => ({ type, props: props || {}, key })
    export const jsxs = jsx
  `)
  const rnMod = moduleURL(`
    export const ActivityIndicator = 'ActivityIndicator'
    export const Modal = 'Modal'
    export const Animated = { View: 'AnimatedView' }
    export const Pressable = 'Pressable'
    export const ScrollView = 'ScrollView'
    export const Text = 'Text'
    export const View = 'View'
    export const StyleSheet = { hairlineWidth: 1, create: s => s }
  `)
  const iconMod = moduleURL(`
    const icon = name => () => ({ type: name, props: {} })
    export const ArrowDown = icon('ArrowDown')
    export const ChevronLeft = icon('ChevronLeft')
    export const ChevronRight = icon('ChevronRight')
    export const FileDiff = icon('FileDiff')
    export const FileText = icon('FileText')
    export const Layers = icon('Layers')
    export const Share2 = icon('Share2')
    export const X = icon('X')
  `)
  const safeAreaMod = moduleURL(`export const SafeAreaView = 'SafeAreaView'`)
  const apiShimMod = moduleURL(`
    import { ApiError, errorMessage, refOf } from ${JSON.stringify(apiURL)}
    export { ApiError, errorMessage, refOf }
    export let turnResultHandler = async () => ({ review: { summary: { status: 'empty' } } })
    export const __setTurnResultHandler = fn => { turnResultHandler = fn }
    export const api = { turnResult: (...args) => turnResultHandler(...args) }
  `)
  const cacheMod = moduleURL(`
    export const purgeResults = () => {}
    export const readResult = async () => undefined
    export const readReview = async () => undefined
    export const saveResult = () => {}
    export const saveReview = () => {}
  `)
  const filesMod = moduleURL(`
    export const retained = new Set()
    export const exportResultFile = async () => {}
    export const retainResultImageSlot = (_sc, _s, key) => {
      retained.add(key)
      return () => retained.delete(key)
    }
  `)
  const themeMod = moduleURL(`
    export const mono = 'monospace'
    export const useTheme = () => ({ c: { canvas: '#fff', border: '#ddd', text: '#111', muted: '#666', hover: '#eee', danger: '#c00', bubble: '#f5f5f5' } })
  `)
  const lightboxMod = moduleURL(`export const ImageLightbox = 'ImageLightbox'`)
  const reportMod = moduleURL(`export const ReportPreview = 'ReportPreview'`)
  const mediaMod = moduleURL(`
    import { createContext } from ${JSON.stringify(reactMod)}
    export const seenImageTargets = []
    export const ResultMediaContext = createContext(null)
    export const InlinePicture = 'InlinePicture'
    export const useResultImage = (_conn, target) => {
      if (target) seenImageTargets.push({ id: target.id, name: target.name, version: target.version, ...(target.turnID ? { turnID: target.turnID } : {}) })
      return { uri: target ? 'file://cache/' + target.id + '@' + (target.version || 'none') : undefined, loading: false }
    }
  `)
  const sheetMod = moduleURL(`export const MenuRow = 'MenuRow'`)
  const shareMod = moduleURL(`export const ShareTurn = 'ShareTurn'`)
  const zoomMod = moduleURL(`export const ZoomableImage = 'ZoomableImage'`)

  const replacements = new Map([
    ['react/jsx-runtime', jsxMod],
    ['react', reactMod],
    ['react-native', rnMod],
    ['lucide-react-native', iconMod],
    ['react-native-safe-area-context', safeAreaMod],
    ['@/lib/api', apiShimMod],
    ['@/lib/resultCache', cacheMod],
    ['@/lib/resultFiles', filesMod],
    ['@/lib/results', resultsURL],
    ['@/lib/theme', themeMod],
    ['@/lib/popupMotion', moduleURL('export const usePopupEntry = () => undefined')],
    ['./ImageLightbox', lightboxMod],
    ['./ReportPreview', reportMod],
    ['./ResultMedia', mediaMod],
    ['./Sheet', sheetMod],
    ['./ShareTurn', shareMod],
    ['./ZoomableImage', zoomMod],
  ])
  const rewritten = js.replace(/\bfrom\s+['"]([^'"]+)['"]/g, (m, spec) => {
    const target = replacements.get(spec)
    return target ? `from ${JSON.stringify(target)}` : m
  })

  const reactRT = await import(reactMod)
  const apiShim = await import(apiShimMod)
  const mediaShim = await import(mediaMod)
  const { TurnResultsEntry, OriginalImageModal } = await import(moduleURL(rewritten))

  const capturedOpen = new Map()
  const renderWithCtx = (el, path = 'root', activeKeys = new Set()) => {
    if (el == null || typeof el === 'boolean' || typeof el === 'string' || typeof el === 'number') return el
    if (Array.isArray(el)) return el.map((child, idx) => renderWithCtx(child, `${path}[${idx}]`, activeKeys))
    if (el.type === '__ctx') {
      const prev = mediaShim.ResultMediaContext.value
      mediaShim.ResultMediaContext.value = el.value
      try {
        return renderWithCtx(el.children, `${path}/ctx`, activeKeys)
      } finally {
        mediaShim.ResultMediaContext.value = prev
      }
    }
    if (el.type === 'InlinePicture' && el.props.target?.id) {
      const openImage = mediaShim.ResultMediaContext.value?.openImage
      capturedOpen.set(el.props.target.id, () => openImage?.(el.props.target))
    }
    if (typeof el.type === 'function') {
      const nodeKey = `${path}:${el.type.name || 'anon'}:${el.key ?? ''}`
      activeKeys.add(nodeKey)
      let out
      for (let pass = 0; pass < 8; pass++) {
        reactRT.__beginNode(nodeKey)
        out = el.type(el.props)
        if (!reactRT.__didUpdateDuringRender()) break
      }
      return renderWithCtx(out, nodeKey, activeKeys)
    }
    const props = { ...el.props }
    if ('children' in props) {
      props.children = renderWithCtx(props.children, `${path}/${String(el.type)}`, activeKeys)
    }
    return { type: el.type, props }
  }
  const mountWithCtx = el => {
    const activeKeys = new Set()
    const out = renderWithCtx(el, 'root', activeKeys)
    reactRT.__pruneNodes(activeKeys)
    reactRT.__flushEffects()
    return out
  }
  const findAll = (node, pred, out = []) => {
    if (!node || typeof node !== 'object') return out
    if (Array.isArray(node)) {
      for (const item of node) findAll(item, pred, out)
      return out
    }
    if (pred(node)) out.push(node)
    if (node.props && 'children' in node.props) findAll(node.props.children, pred, out)
    return out
  }

  const connection = { gateway: 'https://gw', token: 'tok', scope: 'scope:tr', session: ref, online: true }
  mediaShim.ResultMediaContext.value = { connection, openImage: () => {} }
  const imgA = { id: 'img_A', name: 'a.png', version: 'v1', status: 'ready' }
  const imgBV1 = { id: 'img_B', name: 'b.png', version: 'v1', status: 'ready' }
  const imgBV2 = { id: 'img_B', name: 'b-updated.png', version: 'v2', status: 'ready' }
  const imgC = { id: 'img_C', name: 'c.png', version: 'v1', status: 'ready' }
  const makeResult = images => ({ review: { summary: { status: 'empty' } }, images })

  // Keep api.turnResult pending during gallery push transitions so `pushed` drives state cleanly.
  let rejectTurnResult
  apiShim.__setTurnResultHandler(() => new Promise((_resolve, reject) => { rejectTurnResult = reject }))

  // 1. Open TurnResultsModal and tap B(v1) -> lightbox at 2/3.
  let currentResult = makeResult([imgA, imgBV1, imgC])
  const fallback = mountWithCtx({ type: TurnResultsEntry, props: {
    turnID: turn, result: currentResult, shownImages: new Set([imgBV1.id]),
  } })
  const previews = findAll(fallback, n => n.type === 'InlinePicture')
  assert.deepEqual(previews.map(p => p.props.target.id), ['img_A', 'img_C'])
  assert.ok(previews.every(p => p.props.target.turnID === turn))
  assert.deepEqual(previews[0].props.gallery.map(p => p.id), ['img_A', 'img_C'])
  let tree = mountWithCtx({ type: TurnResultsEntry, props: { turnID: turn, result: currentResult } })
  const entryBtn = findAll(tree, n => n.type === 'Pressable' && String(n.props.accessibilityLabel || '').includes('查看本轮结果'))[0]
  assert.ok(entryBtn)
  entryBtn.props.onPress()
  tree = mountWithCtx({ type: TurnResultsEntry, props: { turnID: turn, result: currentResult } })
  assert.equal(findAll(tree, n => n.type === 'InlinePicture').length, 3)
  assert.equal(typeof capturedOpen.get('img_B'), 'function')
  capturedOpen.get('img_B')()
  tree = mountWithCtx({ type: TurnResultsEntry, props: { turnID: turn, result: currentResult } })
  let lightbox = findAll(tree, n => n.type === 'ImageLightbox')[0]
  assert.ok(lightbox, 'expected ImageLightbox open for B(v1)')
  assert.equal(lightbox.props.embedded, true)
  const resultModals = findAll(tree, n => n.type === 'Modal')
  assert.equal(resultModals.length, 1)
  assert.equal(resultModals[0].props.onRequestClose, lightbox.props.onBack)
  assert.equal(lightbox.props.index, 1)
  assert.equal(lightbox.props.total, 3)
  assert.equal(lightbox.props.resetKey, `img_B:${turn}:v1`)
  assert.equal(mediaShim.seenImageTargets.at(-1)?.turnID, turn)
  assert.equal(lightbox.props.title, 'b.png')
  assert.equal(typeof lightbox.props.onPrev, 'function')
  assert.equal(typeof lightbox.props.onNext, 'function')

  // 2. Push [A, B(v2), C] -> lightbox stays 2/3, upgrades to B(v2), and reloads v2.
  mediaShim.seenImageTargets.length = 0
  currentResult = makeResult([imgA, imgBV2, imgC])
  tree = mountWithCtx({ type: TurnResultsEntry, props: { turnID: turn, result: currentResult } })
  lightbox = findAll(tree, n => n.type === 'ImageLightbox')[0]
  assert.ok(lightbox, 'expected ImageLightbox open after B v1 -> v2')
  assert.equal(lightbox.props.index, 1)
  assert.equal(lightbox.props.total, 3)
  assert.equal(lightbox.props.resetKey, `img_B:${turn}:v2`)
  assert.equal(lightbox.props.title, 'b-updated.png')
  assert.equal(mediaShim.seenImageTargets.at(-1)?.version, 'v2')
  assert.equal(mediaShim.seenImageTargets.at(-1)?.turnID, turn)

  // 3. Push [A, C] (removing B from result.images) -> lightbox must NOT snap back to home; it degrades to single-picture mode keeping B(v2)!
  currentResult = makeResult([imgA, imgC])
  tree = mountWithCtx({ type: TurnResultsEntry, props: { turnID: turn, result: currentResult } })
  lightbox = findAll(tree, n => n.type === 'ImageLightbox')[0]
  assert.ok(lightbox, 'expected ImageLightbox to stay open in single-picture mode when B is removed')
  assert.equal(lightbox.props.index, 0)
  assert.equal(lightbox.props.total, 1)
  assert.equal(lightbox.props.resetKey, `img_B:${turn}:v2`)
  assert.equal(lightbox.props.title, 'b-updated.png')
  assert.equal(lightbox.props.onPrev, undefined)
  assert.equal(lightbox.props.onNext, undefined)

  // 4. Reject turnResult API with 404 -> current becomes undefined -> modal returns to home and clears page state.
  rejectTurnResult(new apiShim.ApiError('not found', 404))
  await new Promise(resolve => setTimeout(resolve, 0))
  tree = mountWithCtx({ type: TurnResultsEntry, props: { turnID: turn, result: currentResult } })
  assert.equal(findAll(tree, n => n.type === 'ImageLightbox').length, 0)

  // 4b. Retry after 404 returns [A, C] -> must STAY on home and NOT reopen removed B!
  mediaShim.seenImageTargets.length = 0
  apiShim.__setTurnResultHandler(async () => makeResult([imgA, imgC]))
  const retryBtn = findAll(tree, n => n.type === 'Pressable' && findAll(n, c => c.type === 'Text' && c.props.children === '重试').length > 0)[0]
  assert.ok(retryBtn, 'expected retry button on home after 404')
  retryBtn.props.onPress()
  tree = mountWithCtx({ type: TurnResultsEntry, props: { turnID: turn, result: currentResult } })
  await new Promise(resolve => setTimeout(resolve, 0))
  tree = mountWithCtx({ type: TurnResultsEntry, props: { turnID: turn, result: currentResult } })
  assert.equal(findAll(tree, n => n.type === 'ImageLightbox').length, 0, 'retry after 404 must not reopen removed picture B')
  assert.equal(mediaShim.seenImageTargets.some(t => t.id === 'img_B'), false, 'must not re-request removed picture B after 404 recovery')

  // 5. OriginalImageModal also preserves upgraded B(v2) without reverting to B(v1) when gallery removes B.
  reactRT.__resetRuntime()
  const g1 = [imgA, imgBV1, imgC]
  const g2 = [imgA, imgBV2, imgC]
  const g3 = [imgA, imgC]
  tree = mountWithCtx({ type: OriginalImageModal, props: { connection, target: imgA, gallery: g1, onClose: () => {} } })
  lightbox = findAll(tree, n => n.type === 'ImageLightbox')[0]
  assert.equal(lightbox.props.index, 0)
  lightbox.props.onNext()
  tree = mountWithCtx({ type: OriginalImageModal, props: { connection, target: imgA, gallery: g1, onClose: () => {} } })
  lightbox = findAll(tree, n => n.type === 'ImageLightbox')[0]
  assert.equal(lightbox.props.resetKey, 'img_B:v1')

  tree = mountWithCtx({ type: OriginalImageModal, props: { connection, target: imgA, gallery: g2, onClose: () => {} } })
  lightbox = findAll(tree, n => n.type === 'ImageLightbox')[0]
  assert.equal(lightbox.props.resetKey, 'img_B:v2')
  assert.equal(lightbox.props.title, 'b-updated.png')

  tree = mountWithCtx({ type: OriginalImageModal, props: { connection, target: imgA, gallery: g3, onClose: () => {} } })
  lightbox = findAll(tree, n => n.type === 'ImageLightbox')[0]
  assert.equal(lightbox.props.index, 0)
  assert.equal(lightbox.props.total, 1)
  assert.equal(lightbox.props.resetKey, 'img_B:v2')
  assert.equal(lightbox.props.title, 'b-updated.png')
  reactRT.__resetRuntime()
})

async function resultMediaHarness() {
  const ts = await import('typescript')
  const transpile = relPath => ts.transpileModule(
    readFileSync(new URL(relPath, import.meta.url), 'utf8'),
    {
      compilerOptions: {
        module: ts.ModuleKind.ESNext,
        target: ts.ScriptTarget.ES2022,
        jsx: ts.JsxEmit.ReactJSX,
      },
    },
  ).outputText

  const moduleURL = code => 'data:text/javascript;base64,' + Buffer.from(code).toString('base64')
  const resultsURL = new URL('../src/lib/results.ts', import.meta.url).href
  const apiURL = new URL('../src/lib/api.ts', import.meta.url).href

  const reactMod = moduleURL(`
    const hooksByNode = new Map()
    let currentNode = null
    let hookIndex = 0
    const pendingEffects = []
    export const __resetRuntime = () => {
      for (const [, st] of hooksByNode) {
        for (const h of st.hooks) {
          if (h && h.kind === 'effect' && typeof h.cleanup === 'function') h.cleanup()
        }
      }
      hooksByNode.clear()
      pendingEffects.length = 0
    }
    export const __beginNode = key => {
      let node = hooksByNode.get(key)
      if (!node) {
        node = { hooks: [] }
        hooksByNode.set(key, node)
      }
      currentNode = node
      hookIndex = 0
    }
    export const __flushEffects = () => {
      while (pendingEffects.length) {
        const entry = pendingEffects.shift()
        if (typeof entry.cleanup === 'function') entry.cleanup()
        entry.cleanup = entry.fn()
      }
    }
    const depsChanged = (prev, next) => !prev || !next || prev.length !== next.length || prev.some((v, i) => !Object.is(v, next[i]))
    export function createContext(defaultValue) { return { value: defaultValue } }
    export function useContext(ctx) { return ctx.value }
    export function useState(init) {
      const node = currentNode
      const idx = hookIndex++
      if (idx >= node.hooks.length) {
        node.hooks[idx] = { kind: 'state', value: typeof init === 'function' ? init() : init }
      }
      const slot = node.hooks[idx]
      const set = next => { slot.value = typeof next === 'function' ? next(slot.value) : next }
      return [slot.value, set]
    }
    export function useRef(init) {
      const node = currentNode
      const idx = hookIndex++
      if (idx >= node.hooks.length) node.hooks[idx] = { kind: 'ref', current: init }
      return node.hooks[idx]
    }
    export function useEffect(fn, deps) {
      const node = currentNode
      const idx = hookIndex++
      const prev = node.hooks[idx]
      if (!prev || depsChanged(prev.deps, deps)) {
        const entry = prev || { kind: 'effect', cleanup: undefined }
        entry.deps = deps
        entry.fn = fn
        node.hooks[idx] = entry
        pendingEffects.push(entry)
      }
    }
  `)
  const jsxMod = moduleURL(`
    export const Fragment = Symbol('Fragment')
    export const jsx = (type, props, key) => ({ type, props: props || {}, key })
    export const jsxs = jsx
  `)
  const rnMod = moduleURL(`
    export const ActivityIndicator = 'ActivityIndicator'
    export const Pressable = 'Pressable'
    export const Text = 'Text'
    export const View = 'View'
    export const StyleSheet = { hairlineWidth: 1, create: s => s }
  `)
  const iconMod = moduleURL(`export const ImageOff = 'ImageOff'`)
  const themeMod = moduleURL(`export const useTheme = () => ({ c: { bubble: '#fff', border: '#ddd', muted: '#666' } })`)
  const mdMod = moduleURL(`export const MarkdownView = 'MarkdownView'`)
  const safeThumbMod = moduleURL(`export const SafeThumbnail = 'SafeThumbnail'; export const messageThumbnailSize = { width: 148, height: 98 }`)
  const cacheMod = moduleURL(`
    export const purgeResults = () => {}
    export const readResult = async () => ({ images: [{ id: 'img_unversioned_message', version: 'v2' }] })
  `)

  const stateCode = readFileSync(new URL('../src/lib/resultImageState.ts', import.meta.url), 'utf8')
  const stateMod = moduleURL(stripTypeScriptTypes(stateCode).replace(/from '\.\/results'/g, `from ${JSON.stringify(resultsURL)}`))
  const webFilesCode = readFileSync(new URL('../src/lib/resultFiles.web.ts', import.meta.url), 'utf8')
  const webFilesMod = moduleURL(
    stripTypeScriptTypes(webFilesCode)
      .replace(/from '\.\/results'/g, `from ${JSON.stringify(resultsURL)}`)
      .replace(/from '\.\/resultImageState'/g, `from ${JSON.stringify(stateMod)}`),
  )
  const loaderCode = readFileSync(new URL('../src/lib/resultImageLoader.ts', import.meta.url), 'utf8')
  const loaderMod = moduleURL(
    stripTypeScriptTypes(loaderCode)
      .replace(/from '\.\/api'/g, `from ${JSON.stringify(apiURL)}`)
      .replace(/from '\.\/results'/g, `from ${JSON.stringify(resultsURL)}`)
      .replace(/from '\.\/resultImageState'/g, `from ${JSON.stringify(stateMod)}`),
  )
  const apiShimMod = moduleURL(`
    import { ApiError, refOf } from ${JSON.stringify(apiURL)}
    export { ApiError, refOf }
    export let attachmentHandler = async () => { throw new ApiError('offline', 503) }
    export const __setAttachmentHandler = fn => { attachmentHandler = fn }
    export const api = { attachment: (...args) => attachmentHandler(...args) }
  `)

  const mediaJS = transpile('../src/components/ResultMedia.tsx')
  const replacements = new Map([
    ['react/jsx-runtime', jsxMod],
    ['react', reactMod],
    ['react-native', rnMod],
    ['lucide-react-native', iconMod],
    ['@/lib/api', apiShimMod],
    ['@/lib/results', resultsURL],
    ['@/lib/resultFiles', webFilesMod],
    ['@/lib/resultImageLoader', loaderMod],
    ['@/lib/resultCache', cacheMod],
    ['@/lib/theme', themeMod],
    ['./MarkdownView', mdMod],
    ['./SafeThumbnail', safeThumbMod],
  ])
  const rewrittenMedia = mediaJS.replace(/\bfrom\s+['"]([^'"]+)['"]/g, (m, spec) => {
    const target = replacements.get(spec)
    return target ? `from ${JSON.stringify(target)}` : m
  })

  const reactRT = await import(reactMod)
  const apiShim = await import(apiShimMod)
  const rfWeb = await import(webFilesMod)
  const { loadResultImage } = await import(loaderMod)
  const media = await import(moduleURL(rewrittenMedia))
  const stateRT = await import(stateMod)
  return { reactRT, apiShim, rfWeb, loadResultImage, stateRT, ...media }
}

test('missing photos retry only by attachment within the original turn and reopen after backfill', async t => {
  const { reactRT, apiShim, stateRT, InlinePicture, ResultMediaContext } = await resultMediaHarness()
  const scope = 'scope:attachment-recovery'
  stateRT.activateResultImageScope(scope)
  t.after(() => { reactRT.__resetRuntime(); ResultMediaContext.value = null })
  const connection = { scope, session: ref, gateway: 'https://gw', token: 'tok', online: true }
  const target = { id: 'img_original', turnID: turn }
  const opened = []
  ResultMediaContext.value = { connection, openImage: (...args) => opened.push(args) }
  const calls = []
  apiShim.__setAttachmentHandler(async (_gw, _token, session, id, thumbnail, _signal, turnID) => {
    calls.push([refOf(session), id, thumbnail, turnID])
    if (calls.length === 1) throw new ApiError('not found', 404)
    return { mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==' }
  })
  const render = (status = 'missing', image = target) => {
    reactRT.__beginNode('inline')
    const node = InlinePicture({ status, target: image, gallery: [{ id: 'unrelated' }] })
    reactRT.__flushEffects()
    return node.props.children.props
  }
  assert.equal(render('unavailable').disabled, true)
  assert.equal(render('pending').disabled, true)
  assert.equal(render().accessibilityLabel, '重新加载图片')
  assert.deepEqual(calls, [])
  render().onPress()
  assert.equal(render().children.type, 'ActivityIndicator')
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(render().accessibilityLabel, '重新加载图片')
  render().onPress()
  render()
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(render().children.type, 'SafeThumbnail')
  render().onPress()
  assert.deepEqual(opened, [[target, undefined]])
  assert.equal(render('missing', { ...target, turnID: turn + '2' }).accessibilityLabel, '重新加载图片')
  assert.deepEqual(calls, Array(2).fill([refOf(ref), target.id, true, turn]))
})

test('a ready turn update restores matching inline photos and gallery order without changing the transcript', async t => {
  const { MessageParts, ResultMediaContext } = await resultMediaHarness()
  t.after(() => { ResultMediaContext.value = null })
  const images = ['late', 'waiting', 'pinned', 'blocked'].map(id => ({ id, status: 'ready', version: 'v2' }))
  ResultMediaContext.value = { connection: { turnResults: new Map([[turn, { images }]]) } }
  const parts = [text('A'), slot('late', 'missing'), text('B'), slot('waiting', 'pending'),
    { ...slot('pinned', 'missing'), version: 'v1' }, slot('blocked', 'unavailable'), slot('other', 'missing')]
  const render = turnID => MessageParts({ parts, turnID }).props.children[0].filter(n => n.props.target).map(n => n.props)
  assert.equal(render(turn + '2')[0].status, 'missing')
  const updated = render(turn)
  assert.deepEqual(updated.map(p => p.status), ['ready', 'ready', 'missing', 'unavailable', 'missing'])
  assert.deepEqual(updated[0].gallery.map(p => [p.id, p.version]), [['late', 'v2'], ['waiting', 'v2']])
  assert.equal(parts[1].status, 'missing')
})

test('ResultMedia useResultImage preserves previewFallback across manual retry so freshly loaded Web thumbnail appears while full fetch is pending', async () => {
  const { reactRT, apiShim, rfWeb, loadResultImage, stateRT, useResultImage: runResultImageHook } = await resultMediaHarness()
  const scope = 'scope:r53-retry-web'
  stateRT.activateResultImageScope(scope)
  const connection = { gateway: 'https://gw', token: 'tok', scope, session: ref, online: true }
  const target = { id: 'img_retry_web_503', name: 'shot.png', version: 'v1' }
  const thumbPNG = { name: 'shot.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==' }
  const fullPNG = { name: 'shot.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==' }

  let fullCalls = 0
  let resolveFull3
  apiShim.__setAttachmentHandler(async (_gw, _tok, _s, _id, thumbnail) => {
    if (thumbnail) return thumbPNG
    fullCalls++
    if (fullCalls <= 2) throw new ApiError('offline', 503)
    return new Promise(resolve => { resolveFull3 = resolve })
  })

  const renderHook = (attempt, currentTarget = target) => {
    reactRT.__beginNode('lightbox-hook')
    const val = runResultImageHook(connection, currentTarget, false, attempt)
    reactRT.__flushEffects()
    return val
  }

  // Attempt 0 -> 503 with NO cached thumbnail.
  renderHook(0)
  await new Promise(resolve => setTimeout(resolve, 0))
  let cur = renderHook(0)
  assert.equal(cur.uri, undefined)
  assert.equal(cur.error, '暂时无法连接图片来源')
  assert.equal(cur.previewFallback, true)

  // Manual retry #1 -> second 503 with NO cached thumbnail.
  renderHook(1)
  await new Promise(resolve => setTimeout(resolve, 0))
  cur = renderHook(1)
  assert.equal(cur.uri, undefined)
  assert.equal(cur.error, '暂时无法连接图片来源')
  assert.equal(cur.previewFallback, true)

  // Manual retry #2 -> full fetch #3 stays PENDING.
  cur = renderHook(2)
  assert.equal(cur.loading, true)
  assert.equal(cur.uri, undefined)

  // While full fetch #3 is still pending, thumbnail loads on Web cache adapter!
  const cThumb = new AbortController()
  const webDeps = {
    fetchAttachment: apiShim.api.attachment,
    purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
    readResultImage: rfWeb.readResultImage,
    beginResultImageRequest: rfWeb.beginResultImageRequest,
    finishResultImageRequest: rfWeb.finishResultImageRequest,
    hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
    isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
    isResultImageRequestValid: rfWeb.isResultImageRequestValid,
    saveResultImageWithToken: rfWeb.saveResultImageWithToken,
    revokeResultImage: rfWeb.revokeResultImage,
    recordResultImageSuccess: rfWeb.recordResultImageSuccess,
    recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
    getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
    subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
    subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
    wasResultImagePreviewFallback: rfWeb.wasResultImagePreviewFallback,
  }
  await loadResultImage({
    gateway: connection.gateway,
    token: connection.token,
    scope,
    session: ref,
    id: target.id,
    version: target.version,
    thumbnail: true,
    online: true,
    signal: cThumb.signal,
    onState: () => {},
    deps: webDeps,
  })
  // Lightbox hook must immediately display the new Web thumbnail while full fetch #3 is STILL pending!
  cur = renderHook(2)
  assert.equal(cur.uri, `data:${thumbPNG.mime};base64,${thumbPNG.data}`)
  assert.equal(cur.previewFallback, true)
  assert.equal(cur.offline, true)

  // Full fetch #3 resolves -> transitions to full Data URI and exits previewFallback.
  resolveFull3(fullPNG)
  await new Promise(resolve => setTimeout(resolve, 0))
  cur = renderHook(2)
  assert.equal(cur.uri, `data:${fullPNG.mime};base64,${fullPNG.data}`)
  assert.equal(cur.previewFallback, undefined)

  cThumb.abort()
  reactRT.__resetRuntime()

  // Part 2: When 503 is ALREADY displaying a cached Web thumbnail, manual retry while full fetch is pending must keep showing the cached thumbnail (never flash to a spinner) and still adopt a newer thumbnail.
  const target2 = { id: 'img_retry_web_503_keeps_thumb', name: 'shot2.png', version: 'v1' }
  const thumbPNG2 = { name: 'shot2.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8/5+hHgAHggJ/PchI7wAAAABJRU5ErkJggg==' }
  let thumb2Calls = 0
  let full2Calls = 0
  let resolveRetryFull
  apiShim.__setAttachmentHandler(async (_gw, _tok, _s, _id, thumbnail) => {
    if (thumbnail) return ++thumb2Calls === 1 ? thumbPNG : thumbPNG2
    full2Calls++
    if (full2Calls === 1) throw new ApiError('offline', 503)
    return new Promise(resolve => { resolveRetryFull = resolve })
  })

  // Seed Web thumbnail into cache while keeping a temporary mount ref, then mount lightbox hook.
  const releaseSeed = rfWeb.retainResultImageSlot(scope, refOf(ref), resultImageCacheKey(target2.id, true, undefined, target2.version))
  const cSeedThumb = new AbortController()
  await loadResultImage({
    gateway: connection.gateway,
    token: connection.token,
    scope,
    session: ref,
    id: target2.id,
    version: target2.version,
    thumbnail: true,
    online: true,
    signal: cSeedThumb.signal,
    onState: () => {},
    deps: webDeps,
  })
  cSeedThumb.abort()

  // Attempt 0 -> 503 falls back to cached Web thumbPNG; release external ref so only useResultImage retains it.
  renderHook(0, target2)
  await new Promise(resolve => setTimeout(resolve, 0))
  cur = renderHook(0, target2)
  const thumb1Uri = `data:${thumbPNG.mime};base64,${thumbPNG.data}`
  const thumb2Uri = `data:${thumbPNG2.mime};base64,${thumbPNG2.data}`
  assert.equal(cur.uri, thumb1Uri)
  assert.equal(cur.previewFallback, true)
  releaseSeed()

  // Manual retry (attempt 0 -> 1) starts pending full request -> cached thumbnail MUST stay visible!
  cur = renderHook(1, target2)
  assert.equal(cur.uri, thumb1Uri, 'manual retry must keep showing cached thumbnail while full fetch is pending')
  assert.equal(cur.previewFallback, true)

  // A fresher thumbnail arrives while retry full request is still pending -> updates immediately.
  const cFreshThumb = new AbortController()
  await loadResultImage({
    gateway: connection.gateway,
    token: connection.token,
    scope,
    session: ref,
    id: target2.id,
    version: target2.version,
    thumbnail: true,
    online: true,
    signal: cFreshThumb.signal,
    onState: () => {},
    deps: webDeps,
  })
  cur = renderHook(1, target2)
  assert.equal(cur.uri, thumb2Uri)
  assert.equal(cur.previewFallback, true)

  // Retry full request resolves -> transitions to full image and exits previewFallback.
  resolveRetryFull(fullPNG)
  await new Promise(resolve => setTimeout(resolve, 0))
  cur = renderHook(1, target2)
  assert.equal(cur.uri, `data:${fullPNG.mime};base64,${fullPNG.data}`)
  assert.equal(cur.previewFallback, undefined)

  cFreshThumb.abort()
  // A pushed version must replace an unversioned message's previous picture.
  const message = { id: 'img_unversioned_message', turnID: turn }
  connection.turnResults = new Map([[turn, { images: [{ id: message.id, version: 'v1' }] }]])
  apiShim.__setAttachmentHandler(async () => ({ ...fullPNG, version: 'v1' }))
  renderHook(0, message)
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.ok(renderHook(0, message).uri)
  connection.turnResults.set(turn, { images: [{ id: message.id, version: 'v2' }] })
  assert.equal(renderHook(0, message).uri, undefined)
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(renderHook(0, message).uri, undefined)
  connection.turnResults.clear()
  connection.online = false
  renderHook(0, message)
  await new Promise(resolve => setTimeout(resolve, 0))
  assert.equal(renderHook(0, message).uri, undefined, 'offline messages must respect the cached turn version')
  reactRT.__resetRuntime()
})

test('TurnResults lightbox and loadResultImage isolate per-turn versions sharing the same attachment ID', async () => {
  const resultsURL = new URL('../src/lib/results.ts', import.meta.url).href
  const apiURL = new URL('../src/lib/api.ts', import.meta.url).href
  const stateCode = readFileSync(new URL('../src/lib/resultImageState.ts', import.meta.url), 'utf8')
  const webFilesCode = readFileSync(new URL('../src/lib/resultFiles.web.ts', import.meta.url), 'utf8')
  const loaderCode = readFileSync(new URL('../src/lib/resultImageLoader.ts', import.meta.url), 'utf8')
  const moduleURL = text => 'data:text/javascript;base64,' + Buffer.from(text).toString('base64')
  const stateMod = moduleURL(stripTypeScriptTypes(stateCode.replace("'./results'", JSON.stringify(resultsURL))))
  const webFilesMod = moduleURL(stripTypeScriptTypes(
    webFilesCode
      .replace("'./results'", JSON.stringify(resultsURL))
      .replace("'./resultImageState'", JSON.stringify(stateMod)),
  ))
  const loaderMod = moduleURL(stripTypeScriptTypes(
    loaderCode
      .replace("'./api'", JSON.stringify(apiURL))
      .replace("'./results'", JSON.stringify(resultsURL)),
  ))
  const stateRT = await import(stateMod)
  const rfWeb = await import(webFilesMod)
  const { loadResultImage } = await import(loaderMod)

  const scope = 'scope:r71-turn-isolation'
  stateRT.activateResultImageScope(scope)
  const turnA = 'turn_r71_mobile_a01'
  const turnB = 'turn_r71_mobile_b02'
  const sharedID = 'img_r71_shared_0001'
  const pngA = { name: 'a.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==' }
  const pngB = { name: 'b.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==' }
  const seenTurnIDs = []
  let revokeTurnA = false
  const deps = {
    fetchAttachment: async (_gw, _tok, _s, _id, _thumb, _sig, reqTurnID) => {
      seenTurnIDs.push(reqTurnID)
      if (reqTurnID === turnA) {
        if (revokeTurnA) throw new ApiError('not found', 404)
        return pngA
      }
      if (reqTurnID === turnB) return pngB
      throw new ApiError('unexpected turn', 500)
    },
    purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
    readResultImage: rfWeb.readResultImage,
    beginResultImageRequest: rfWeb.beginResultImageRequest,
    finishResultImageRequest: rfWeb.finishResultImageRequest,
    hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
    isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
    isResultImageRequestValid: rfWeb.isResultImageRequestValid,
    saveResultImageWithToken: rfWeb.saveResultImageWithToken,
    revokeResultImage: rfWeb.revokeResultImage,
    recordResultImageSuccess: rfWeb.recordResultImageSuccess,
    recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
    getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
    subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
    subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
    wasResultImagePreviewFallback: rfWeb.wasResultImagePreviewFallback,
  }

  const releaseThumbA = rfWeb.retainResultImageSlot(scope, refOf(ref), resultImageCacheKey(sharedID, true, turnA))
  const releaseThumbB = rfWeb.retainResultImageSlot(scope, refOf(ref), resultImageCacheKey(sharedID, true, turnB))
  const statesA = []
  const statesB = []
  const cA = new AbortController()
  const cB = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: sharedID, turnID: turnA, thumbnail: true, online: true, signal: cA.signal, onState: s => statesA.push(s), deps })
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: sharedID, turnID: turnB, thumbnail: true, online: true, signal: cB.signal, onState: s => statesB.push(s), deps })
  assert.deepEqual(seenTurnIDs, [turnA, turnB])
  assert.equal(statesA.at(-1)?.uri, `data:${pngA.mime};base64,${pngA.data}`)
  assert.equal(statesB.at(-1)?.uri, `data:${pngB.mime};base64,${pngB.data}`)
  assert.equal(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(sharedID, true, turnA)), `data:${pngA.mime};base64,${pngA.data}`)
  assert.equal(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(sharedID, true, turnB)), `data:${pngB.mime};base64,${pngB.data}`)

  // Revoking (404) turn A must NOT revoke or evict turn B's cached slot!
  revokeTurnA = true
  const cARevoke = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: sharedID, turnID: turnA, thumbnail: false, online: true, signal: cARevoke.signal, onState: () => {}, deps })
  assert.equal(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(sharedID, true, turnA)), undefined)
  assert.equal(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(sharedID, true, turnB)), `data:${pngB.mime};base64,${pngB.data}`)

  cA.abort()
  cB.abort()
  cARevoke.abort()
  releaseThumbA()
  releaseThumbB()
})

test('loadResultImage validates target version against unversioned old-gateway responses and isolates same-turn version updates', async () => {
  const { createHash } = await import('node:crypto')
  const resultsURL = new URL('../src/lib/results.ts', import.meta.url).href
  const apiURL = new URL('../src/lib/api.ts', import.meta.url).href
  const resultsMod = await import(resultsURL)
  const stateCode = readFileSync(new URL('../src/lib/resultImageState.ts', import.meta.url), 'utf8')
  const webFilesCode = readFileSync(new URL('../src/lib/resultFiles.web.ts', import.meta.url), 'utf8')
  const loaderCode = readFileSync(new URL('../src/lib/resultImageLoader.ts', import.meta.url), 'utf8')
  const moduleURL = text => 'data:text/javascript;base64,' + Buffer.from(text).toString('base64')
  const stateMod = moduleURL(stripTypeScriptTypes(stateCode.replace("'./results'", JSON.stringify(resultsURL))))
  const webFilesMod = moduleURL(stripTypeScriptTypes(
    webFilesCode
      .replace("'./results'", JSON.stringify(resultsURL))
      .replace("'./resultImageState'", JSON.stringify(stateMod)),
  ))
  const loaderMod = moduleURL(stripTypeScriptTypes(
    loaderCode
      .replace("'./api'", JSON.stringify(apiURL))
      .replace("'./results'", JSON.stringify(resultsURL)),
  ))
  const stateRT = await import(stateMod)
  const rfWeb = await import(webFilesMod)
  const { loadResultImage } = await import(loaderMod)

  // Verify pure-JS sha256Base64 matches Node crypto SHA-256 exactly.
  const pngA = { name: 'a.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==' }
  const pngB = { name: 'b.png', mime: 'image/png', data: 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==' }
  const sha = b64 => createHash('sha256').update(Buffer.from(b64, 'base64')).digest('hex')
  assert.equal(resultsMod.sha256Base64(''), createHash('sha256').update('').digest('hex'))
  assert.equal(resultsMod.sha256Base64(Buffer.from('abc').toString('base64')), createHash('sha256').update('abc').digest('hex'))
  const verA = sha(pngA.data)
  const verB = sha(pngB.data)
  assert.equal(resultsMod.sha256Base64(pngA.data), verA)
  assert.equal(resultsMod.sha256Base64(pngB.data), verB)
  assert.notEqual(verA, verB)

  const scope = 'scope:r72-version-guard'
  stateRT.activateResultImageScope(scope)
  const turnA = 'turn_r72_ver_a_0001'
  const attID = 'img_r72_ver_000001'
  let handler = async () => pngB
  const deps = {
    fetchAttachment: (...args) => handler(...args),
    purgeResults: (sc, sr) => rfWeb.clearResultFiles(sc, sr),
    readResultImage: rfWeb.readResultImage,
    beginResultImageRequest: rfWeb.beginResultImageRequest,
    finishResultImageRequest: rfWeb.finishResultImageRequest,
    hasActiveSlotRequest: rfWeb.hasActiveSlotRequest,
    isResultImageTokenScopeCurrent: rfWeb.isResultImageTokenScopeCurrent,
    isResultImageRequestValid: rfWeb.isResultImageRequestValid,
    saveResultImageWithToken: rfWeb.saveResultImageWithToken,
    revokeResultImage: rfWeb.revokeResultImage,
    recordResultImageSuccess: rfWeb.recordResultImageSuccess,
    recordResultImageSlotOutcome: rfWeb.recordResultImageSlotOutcome,
    getResultImageSlotOutcome: rfWeb.getResultImageSlotOutcome,
    subscribeResultImageSlot: rfWeb.subscribeResultImageSlot,
    subscribeResultImageSlotKey: rfWeb.subscribeResultImageSlotKey,
    wasResultImagePreviewFallback: rfWeb.wasResultImagePreviewFallback,
  }

  // 1. Old gateway ignores turn_id and returns B's unversioned 200 OK -> A lightbox MUST reject B!
  const statesFullReject = []
  const c1 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attID, turnID: turnA, version: verA, thumbnail: false, online: true, signal: c1.signal, onState: s => statesFullReject.push(s), deps })
  assert.equal(statesFullReject.at(-1)?.uri, undefined)
  assert.ok(statesFullReject.at(-1)?.error)
  c1.abort()

  // 2. Old gateway ignores turn_id on thumbnail too -> full verification catches mismatch and rejects B!
  const statesThumbReject = []
  const c2 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attID, turnID: turnA, version: verA, thumbnail: true, online: true, signal: c2.signal, onState: s => statesThumbReject.push(s), deps })
  assert.equal(statesThumbReject.at(-1)?.uri, undefined)
  assert.ok(statesThumbReject.at(-1)?.error)
  c2.abort()

  // 3. New gateway returns matching content.version on resized thumbnail -> accepts in 1 fetch without full round-trip.
  let fetchCount = 0
  handler = async () => { fetchCount++; return { ...pngB, version: verA } }
  const statesThumbOk = []
  const c3 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attID, turnID: turnA, version: verA, thumbnail: true, online: true, signal: c3.signal, onState: s => statesThumbOk.push(s), deps })
  assert.equal(fetchCount, 1)
  assert.equal(statesThumbOk.at(-1)?.uri, `data:${pngB.mime};base64,${pngB.data}`)
  c3.abort()

  // 4. Same-turn thumbnail updates v1 -> v2: offline read for v2 MUST NOT display cached v1!
  const releaseV1 = rfWeb.retainResultImageSlot(scope, refOf(ref), resultImageCacheKey(attID, true, turnA, verA))
  handler = async () => ({ ...pngA, version: verA })
  const c4 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attID, turnID: turnA, version: verA, thumbnail: true, online: true, signal: c4.signal, onState: () => {}, deps })
  assert.equal(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(attID, true, turnA, verA)), `data:${pngA.mime};base64,${pngA.data}`)
  c4.abort()

  handler = async () => { throw new ApiError('offline', 503) }
  const statesV2Offline = []
  const c5 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attID, turnID: turnA, version: verB, thumbnail: true, online: false, signal: c5.signal, onState: s => statesV2Offline.push(s), deps })
  assert.equal(statesV2Offline.at(-1)?.uri, undefined, 'offline read for v2 must not show cached v1 thumbnail')
  assert.ok(statesV2Offline.at(-1)?.error)
  c5.abort()
  releaseV1()

  // 5. Round 73 Finding #1: Old gateway two-request race (req1 returns unversioned
  // v1 thumbnail, req2 returns SHA-256-verified v2 full) MUST store verified v2,
  // never the unverified v1 thumbnail!
  const turnRace = 'turn_r73_f1_race_01'
  const attRace = 'img_r73_f1_race_001'
  const releaseRace = rfWeb.retainResultImageSlot(scope, refOf(ref), resultImageCacheKey(attRace, true, turnRace, verB))
  handler = async (_gw, _tok, _s, _id, isThumb) => (isThumb ? pngA : pngB)
  const statesRace = []
  const c6 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attRace, turnID: turnRace, version: verB, thumbnail: true, online: true, signal: c6.signal, onState: s => statesRace.push(s), deps })
  const wantV2Uri = `data:${pngB.mime};base64,${pngB.data}`
  assert.equal(statesRace.at(-1)?.uri, wantV2Uri, 'two-request verification must save verified v2 bytes, not unverified v1 thumbnail')
  assert.equal(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(attRace, true, turnRace, verB)), wantV2Uri)
  c6.abort()
  releaseRace()

  // 6. Round 73 Finding #2: Revoking (A, v2) on 404 must revoke ALL cached
  // versions for turn A (including older (A, v1) thumb & full on both Web and
  // Native disk across restarts) while leaving turn B's cache intact!
  const turnRevA = 'turn_r73_f2_reva_01'
  const turnRevB = 'turn_r73_f2_revb_02'
  const attRev = 'img_r73_f2_rev_0001'
  const relAV1 = rfWeb.retainResultImageSlot(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevA, verA))
  const relAV2 = rfWeb.retainResultImageSlot(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevA, verB))
  const relBV1 = rfWeb.retainResultImageSlot(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevB, verA))
  handler = async (_gw, _tok, _s, _id, _thumb, _sig, reqTurn) => (reqTurn === turnRevB ? { ...pngA, version: verA } : { ...pngA, version: verA })
  const cRev1 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attRev, turnID: turnRevA, version: verA, thumbnail: true, online: true, signal: cRev1.signal, onState: () => {}, deps })
  const cRevB = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attRev, turnID: turnRevB, version: verA, thumbnail: true, online: true, signal: cRevB.signal, onState: () => {}, deps })
  handler = async () => ({ ...pngB, version: verB })
  const cRev2 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attRev, turnID: turnRevA, version: verB, thumbnail: true, online: true, signal: cRev2.signal, onState: () => {}, deps })
  assert.ok(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevA, verA)))
  assert.ok(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevA, verB)))
  assert.ok(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevB, verA)))

  // Now (A, v2) full image receives 404 -> must clear BOTH (A, v2) AND (A, v1) while preserving (B, v1)!
  handler = async () => { throw new ApiError('not found', 404) }
  const cRev404 = new AbortController()
  await loadResultImage({ gateway: 'https://gw', token: 'tok', scope, session: ref, id: attRev, turnID: turnRevA, version: verB, thumbnail: false, online: true, signal: cRev404.signal, onState: () => {}, deps })
  assert.equal(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevA, verB)), undefined, '404 on (A, v2) must revoke (A, v2)')
  assert.equal(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevA, verA)), undefined, '404 on (A, v2) must also revoke older (A, v1)')
  assert.ok(rfWeb.readResultImage(scope, refOf(ref), resultImageCacheKey(attRev, true, turnRevB, verA)), '404 on turn A must NOT revoke turn B')
  cRev1.abort()
  cRev2.abort()
  cRevB.abort()
  cRev404.abort()
  relAV1()
  relAV2()
  relBV1()
})

test('turn diff preview accepts the selected pi.png snapshot only', () => {
  const data = readFileSync(new URL('../assets/engines/pi.png', import.meta.url)).toString('base64')
  const content = { name: 'pi.png', mime: 'image/png', data }
  const review = { summary: { version: 'v1', status: 'ready' }, patch: { file_id: 'pi', text: '' } }
  const result = { review, content }
  assert.equal(reviewImageUri(result, 'v1', 'pi'), 'data:image/png;base64,' + data)
  assert.equal(reviewImageUri(result, 'v2', 'pi'), undefined)
  assert.equal(reviewImageUri(result, 'v1', 'different'), undefined)
  assert.equal(reviewImageUri({ review }, 'v1', 'pi'), undefined)
  assert.equal(reviewImageUri({ review, content: { ...content, mime: 'image/jpeg' } }, 'v1', 'pi'), undefined)
  assert.equal(reviewImageUri({ review, content: { ...content, data: 'not an image' } }, 'v1', 'pi'), undefined)
  assert.equal(reviewImageUri({ ...result, review: { ...review, patch: { ...review.patch, truncated: true } } }, 'v1', 'pi'), undefined)
})
