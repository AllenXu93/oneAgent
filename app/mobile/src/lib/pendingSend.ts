import { uuid } from 'expo'
import { Platform } from 'react-native'

import { api, ApiError, refOf, type NewSession, type Ref, type RunResult, type SendOptions, type SendResult } from './api'
import type { DraftImage } from './imageDrafts'
import { deleteJSON, deleteSecret, readJSON, readSecret, writeJSON, writeSecret } from './storage'

type Draft =
  | { kind: 'create'; input: NewSession }
  | { kind: 'send'; ref: Ref; text: string; options: SendOptions }

export type PendingSend = Draft & {
  id: string
  created: number
  images: DraftImage[]
  uploaded: string[]
  submitted: boolean
}

export type Accepted = { kind: 'create'; result: RunResult } | { kind: 'send'; result: SendResult }
type Entry = { slot: string; id: string; expires: number }
const lifetime = 24 * 60 * 60 * 1000
const indexKey = (scope: string) => 'oneagent.pending.' + scope
const draftKey = (id: string) => 'oneagent.draft.' + id
const slotKey = (ref?: Ref) => ref ? uuid.v5(refOf(ref), uuid.namespace.url) : 'create'
const web = Platform.OS === 'web'
// Web previews never put drafts, File objects or data URLs into localStorage.
const volatile = new Map<string, PendingSend>()
const webIndex = new Map<string, Entry[]>()

// Serialize updates so completing one conversation cannot drop another's entry.
let writes: Promise<unknown> = Promise.resolve()
function transaction<T>(operation: () => Promise<T>): Promise<T> {
  const result = writes.then(operation)
  writes = result.catch(() => {})
  return result
}

async function saveIndex(scope: string, entries: Entry[]) {
  if (web) webIndex.set(scope, entries)
  else if (entries.length) await writeSecret(indexKey(scope), JSON.stringify(entries))
  else await deleteSecret(indexKey(scope), true)
}

async function erase(id: string) {
  if (web) volatile.delete(id)
  else {
    await deleteJSON(draftKey(id))
    await deleteSecret(draftKey(id) + '.progress', true)
  }
}

async function index(scope: string): Promise<Entry[]> {
  if (!scope) throw new Error('请先连接网关')
  const entries: Entry[] = web ? webIndex.get(scope) ?? [] : JSON.parse(await readSecret(indexKey(scope), true) ?? '[]')
  const active = entries.filter(item => item.expires > Date.now())
  if (entries.length !== active.length) {
    for (const entry of entries) if (!active.includes(entry)) await erase(entry.id)
    await saveIndex(scope, active)
  }
  return active
}

// Retire the slot before deleting any chunks. A crash during cleanup must
// neither bring back an accepted task nor leave its chunks unreachable.
async function retire(scope: string, entries: Entry[], id?: string) {
  const retiring = entries.filter(entry => !id || entry.id === id)
  if (!retiring.length) return
  await saveIndex(scope, entries.map(entry => retiring.includes(entry) ? { ...entry, expires: 0 } : entry))
  for (const entry of retiring) await erase(entry.id)
  await saveIndex(scope, entries.filter(entry => !retiring.includes(entry)))
}

export function clearPending(scope: string) {
  return transaction(async () => retire(scope, await index(scope))).catch(() => {})
}

export function prepareSend(draft: Draft, images: DraftImage[]): PendingSend {
  return { ...draft, id: uuid.v4(), created: Date.now(), images, uploaded: [], submitted: false }
}

export function beginPending(scope: string, attempt: PendingSend) {
  return transaction(async () => {
    const entries = await index(scope)
    const slot = slotKey(attempt.kind === 'send' ? attempt.ref : undefined)
    if (entries.some(entry => entry.slot === slot)) throw new Error('请先处理上一条待确认的发送')
    if (entries.length >= 12) throw new Error('待确认发送过多，请先处理其他会话中的待确认消息')
    // Register first so logout can also clean up an interrupted initial save.
    await saveIndex(scope, [...entries, { slot, id: attempt.id, expires: attempt.created + lifetime }])
    try {
      if (web) volatile.set(attempt.id, attempt)
      else {
        const images = attempt.images.map(({ uri, width, height, fileName, fileSize }) => ({ uri, width, height, fileName, fileSize }))
        await writeJSON(draftKey(attempt.id), { ...attempt, images })
      }
    } catch (error) {
      await erase(attempt.id)
      await saveIndex(scope, entries)
      throw error
    }
  })
}

export function restorePending(scope: string, ref?: Ref) {
  return transaction(async (): Promise<PendingSend | undefined> => {
    const entries = await index(scope)
    const entry = entries.find(value => value.slot === slotKey(ref))
    if (!entry) return
    // A second route can open between two image uploads. Share the live
    // checkpoint as well as the promise, so its retry never uses stale IDs.
    const active = sending.get(entry.id)
    if (active?.scope === scope) return active.attempt
    if (web) return volatile.get(entry.id)
    const saved = await readSecret(draftKey(entry.id) + '.progress', true)
    const draft = await readJSON<PendingSend>(draftKey(entry.id))
    // Registration can be interrupted before the initial draft has committed.
    // A dispatch is impossible without its progress checkpoint.
    if (!draft && !saved && !await readSecret(draftKey(entry.id), true)) {
      await erase(entry.id)
      await saveIndex(scope, entries.filter(item => item.id !== entry.id))
      return
    }
    if (!draft || draft.id !== entry.id ||
        (ref ? draft.kind !== 'send' || refOf(draft.ref) !== refOf(ref) : draft.kind !== 'create')) {
      throw new Error('无法读取上次发送，请稍后重新打开')
    }
    if (!saved) return draft
    const { uploaded, submitted } = JSON.parse(saved)
    if (typeof submitted !== 'boolean' || !Array.isArray(uploaded) ||
        uploaded.some(id => typeof id !== 'string' || !id) || uploaded.length > draft.images.length ||
        (submitted && uploaded.length !== draft.images.length)) throw new Error('附件上传记录不完整')
    return { ...draft, uploaded, submitted }
  })
}

// A late upload or receipt after logout must not recreate a discarded record.
export function checkpoint(scope: string, attempt: PendingSend) {
  return transaction(async () => {
    if (!(await index(scope)).some(value => value.id === attempt.id)) throw new Error('发送记录已失效')
    if (web) volatile.set(attempt.id, attempt)
    else await writeSecret(draftKey(attempt.id) + '.progress',
      JSON.stringify({ uploaded: attempt.uploaded, submitted: attempt.submitted }))
  })
}

export function forgetPending(scope: string, id: string) {
  return transaction(async () => retire(scope, await index(scope), id))
}

// A proxy can return a successful status with a non-gateway response.
// Both the original POST and a later receipt must identify what was accepted.
function acceptance(attempt: PendingSend, result: unknown): Accepted {
  if (result && typeof result === 'object' && !Array.isArray(result)) {
    const { id, native_id, turn_id, mode } = result as RunResult & SendResult
    const present = (value?: string) => typeof value === 'string' && value.length > 0
    if (attempt.kind === 'create') {
      if (present(id) || present(native_id)) return { kind: 'create', result }
    } else if (present(turn_id) || (mode !== 'queued' && present(id))) {
      return { kind: 'send', result }
    }
  }
  throw new Error('无效的网关回执')
}

export async function lookupPending(gateway: string, token: string, attempt: PendingSend) {
  if (!attempt.submitted) return { state: 'upload' as const }
  const receipt = attempt.kind === 'create'
    ? await api.createReceipt(gateway, token, attempt.input.machine, attempt.input.engine, attempt.id)
    : await api.sendReceipt(gateway, token, attempt.ref, attempt.id)
  if (receipt?.state === 'accepted') return { state: 'accepted' as const, accepted: acceptance(attempt, receipt.result) }
  if (receipt?.state === 'rejected') return { state: 'rejected' as const, failure: receipt.failure || '归属机器拒绝了请求' }
  if (receipt?.state !== 'pending' && receipt?.state !== 'unknown') throw new Error('无效的网关回执')
  return { state: receipt.state === 'pending' ? 'pending' as const : 'unknown' as const }
}

type Uploader = (gateway: string, token: string, machine: string, images: DraftImage[],
  attempt: PendingSend, onUpload: () => Promise<void>, checkConnection: () => void) => Promise<string[]>

async function dispatchPending(scope: string, gateway: string, token: string, attempt: PendingSend,
  upload: Uploader, checkConnection: () => void): Promise<Accepted> {
  const machine = attempt.kind === 'create' ? attempt.input.machine : attempt.ref.machine
  const ids = await upload(gateway, token, machine, attempt.images, attempt, () => checkpoint(scope, attempt), checkConnection)
  // Crash between this checkpoint and the HTTP response is always ambiguous.
  checkConnection()
  await checkpoint(scope, { ...attempt, submitted: true })
  attempt.submitted = true
  checkConnection()
  const identity = { request_id: attempt.id, ...(ids.length ? { attachment_ids: ids } : {}) }
  const reply = attempt.kind === 'create'
    ? await api.create(gateway, token, { ...attempt.input, ...identity })
    : await api.send(gateway, token, attempt.ref, attempt.text, { ...attempt.options, ...identity })
  return acceptance(attempt, reply?.result)
}

type Outcome = Awaited<ReturnType<typeof lookupPending>>
const sending = new Map<string, { scope: string; attempt: PendingSend; result: Promise<Outcome> }>()

// Restore and retry always probe first. Merely reopening a screen never POSTs.
// Two instances of the same route can coexist while navigation is animating.
export function resolvePending(scope: string, gateway: string, token: string, attempt: PendingSend,
  action: 'first' | 'check' | 'retry', upload: Uploader, isCurrent = () => true): Promise<Outcome> {
  const active = sending.get(attempt.id)
  if (active) return active.result
  function checkConnection() {
    if (!isCurrent()) throw new Error('连接已更改')
  }
  async function run(): Promise<Outcome> {
    checkConnection()
    if (action !== 'first') {
      const receipt = await lookupPending(gateway, token, attempt)
      if (action === 'check' || receipt.state === 'accepted' || receipt.state === 'rejected' || receipt.state === 'pending') return receipt
    }
    try {
      return { state: 'accepted', accepted: await dispatchPending(scope, gateway, token, attempt, upload, checkConnection) }
    } catch (error) {
      checkConnection()
      if (!attempt.submitted || (error instanceof ApiError && error.status === 401)) throw error
      if (action === 'first' && error instanceof ApiError && [400, 403, 413, 422].includes(error.status)) {
        return { state: 'rejected', failure: error.message }
      }
      return lookupPending(gateway, token, attempt)
    }
  }
  const result = run().finally(() => sending.delete(attempt.id))
  sending.set(attempt.id, { scope, attempt, result })
  return result
}
