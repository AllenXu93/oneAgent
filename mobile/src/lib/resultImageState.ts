import { parseResultImageCacheKey, resultImageCacheKey, resultImageItemIdentity, validTurnID } from './results'

export interface ResultImageRequestToken {
  scope: string
  session: string
  id: string
  turnID?: string
  version?: string
  thumbnail: boolean
  cacheKey: string
  sessionKey: string
  slotKey: string
  itemKey: string
  owner: number
  purgeGen: number
  slotGen: number
  itemSeq: number
}

export interface ResultImageSlotOutcome {
  uri?: string
  error?: string
  offline?: boolean
  revoked?: boolean
  cancelled?: boolean
  cleared?: boolean
  evictedUri?: string
  previewFallback?: boolean
}

export type SaveResultImageOutcome =
  | { status: 'saved'; uri: string }
  | { status: 'fallback' }
  | { status: 'invalidated'; revoked: boolean }

export interface RevokeSlotTarget {
  cacheKey: string
  clearActive: boolean
}

export interface RevokeResultImageDecision {
  accepted: boolean
  sameSlotSuperseded: boolean
  deleteSelf: boolean
  deleteOther: boolean
  bumpOther: boolean
  deleteSlots: RevokeSlotTarget[]
}

let authorized = ''
let scopeGeneration = 0

const sessionPurges = new Map<string, number>()
const slotNextGen = new Map<string, number>()
const slotOwnerGen = new Map<string, number>()
const slotFloorGen = new Map<string, number>()
const slotActiveTokens = new Map<string, Set<ResultImageRequestToken>>()
const slotLatestItemSeq = new Map<string, number>()
const itemSequences = new Map<string, number>()
const itemSuccessSeq = new Map<string, number>()
const itemRevokeSeq = new Map<string, number>()
const slotOutcomes = new Map<string, { gen: number; state: ResultImageSlotOutcome }>()
const slotDataUris = new Map<string, string>()
const slotMountRefs = new Map<string, number>()
const slotPreviewFallback = new Set<string>()
const slotListeners = new Map<string, Set<(outcome: ResultImageSlotOutcome) => void>>()
const itemKnownSlots = new Map<string, Set<string>>()

const makeSessionKey = (scope: string, session: string) => `${scope}\0${session}`
const makeSlotKey = (scope: string, session: string, cacheKey: string) => `${scope}\0${session}\0slot:${cacheKey}`
const makeItemKey = (scope: string, session: string, id: string) => `${scope}\0${session}\0item:${id}`

function registerKnownSlot(scope: string, session: string, cacheKey: string) {
  const parsed = parseResultImageCacheKey(cacheKey)
  if (!parsed) return
  const itemKey = makeItemKey(scope, session, resultImageItemIdentity(parsed.id, parsed.turnID))
  let set = itemKnownSlots.get(itemKey)
  if (!set) {
    set = new Set()
    itemKnownSlots.set(itemKey, set)
  }
  set.add(cacheKey)
}

function notifySlot(slotKey: string, outcome: ResultImageSlotOutcome) {
  const listeners = slotListeners.get(slotKey)
  if (!listeners || listeners.size === 0) return
  for (const listener of [...listeners]) {
    listener(outcome)
  }
}

function hasOtherActiveSlotRequest(token: ResultImageRequestToken): boolean {
  const active = slotActiveTokens.get(token.slotKey)
  if (!active || active.size === 0) return false
  return active.size > 1 || !active.has(token)
}

function evictDataOutcomeIfIdle(slotKey: string) {
  const active = slotActiveTokens.get(slotKey)
  if (active && active.size > 0) return
  const settled = slotOutcomes.get(slotKey)
  if (settled?.state.uri?.startsWith('data:')) {
    slotOutcomes.delete(slotKey)
  }
  const listeners = slotListeners.get(slotKey)
  const mountRefs = slotMountRefs.get(slotKey) ?? 0
  if ((!listeners || listeners.size === 0) && mountRefs === 0) {
    slotDataUris.delete(slotKey)
  }
}

function clearMaps() {
  sessionPurges.clear()
  slotNextGen.clear()
  slotOwnerGen.clear()
  slotFloorGen.clear()
  slotActiveTokens.clear()
  slotLatestItemSeq.clear()
  itemSequences.clear()
  itemSuccessSeq.clear()
  itemRevokeSeq.clear()
  slotOutcomes.clear()
  slotDataUris.clear()
  slotMountRefs.clear()
  slotPreviewFallback.clear()
  slotListeners.clear()
  itemKnownSlots.clear()
}

function deleteSetByPrefix(set: Set<string>, prefix: string) {
  for (const k of set) {
    if (k.startsWith(prefix)) set.delete(k)
  }
}

function deleteByPrefix(map: Map<string, unknown>, prefix: string) {
  for (const k of map.keys()) {
    if (k.startsWith(prefix)) map.delete(k)
  }
}

function allocSlotGen(slotKey: string): number {
  const next = (slotNextGen.get(slotKey) ?? 0) + 1
  slotNextGen.set(slotKey, next)
  slotOwnerGen.set(slotKey, next)
  return next
}

export function activateResultImageScope(scope: string): boolean {
  const changed = scope !== authorized
  if (changed) {
    scopeGeneration++
    clearMaps()
  }
  authorized = scope
  return changed
}

export function clearResultImageScope(scope: string, session?: string) {
  if (session === undefined) {
    if (scope === authorized) {
      authorized = ''
      scopeGeneration++
      clearMaps()
      return
    }
    const prefix = `${scope}\0`
    deleteByPrefix(sessionPurges, prefix)
    deleteByPrefix(slotNextGen, prefix)
    deleteByPrefix(slotOwnerGen, prefix)
    deleteByPrefix(slotFloorGen, prefix)
    deleteByPrefix(slotActiveTokens, prefix)
    deleteByPrefix(slotLatestItemSeq, prefix)
    deleteByPrefix(itemSequences, prefix)
    deleteByPrefix(itemSuccessSeq, prefix)
    deleteByPrefix(itemRevokeSeq, prefix)
    deleteByPrefix(slotOutcomes, prefix)
    deleteByPrefix(slotDataUris, prefix)
    deleteByPrefix(slotMountRefs, prefix)
    deleteSetByPrefix(slotPreviewFallback, prefix)
    deleteByPrefix(slotListeners, prefix)
    deleteByPrefix(itemKnownSlots, prefix)
    return
  }
  const sk = makeSessionKey(scope, session)
  sessionPurges.set(sk, (sessionPurges.get(sk) ?? 0) + 1)
  const prefix = `${sk}\0`
  const pendingNotify: ((outcome: ResultImageSlotOutcome) => void)[] = []
  for (const [k, listeners] of slotListeners) {
    if (k.startsWith(prefix)) {
      for (const listener of listeners) pendingNotify.push(listener)
    }
  }
  deleteByPrefix(slotNextGen, prefix)
  deleteByPrefix(slotOwnerGen, prefix)
  deleteByPrefix(slotFloorGen, prefix)
  deleteByPrefix(slotActiveTokens, prefix)
  deleteByPrefix(slotLatestItemSeq, prefix)
  deleteByPrefix(itemSequences, prefix)
  deleteByPrefix(itemSuccessSeq, prefix)
  deleteByPrefix(itemRevokeSeq, prefix)
  deleteByPrefix(slotOutcomes, prefix)
  deleteByPrefix(slotDataUris, prefix)
  deleteSetByPrefix(slotPreviewFallback, prefix)
  deleteByPrefix(slotListeners, prefix)
  deleteByPrefix(itemKnownSlots, prefix)
  for (const listener of pendingNotify) {
    listener({ error: '图片不可用', revoked: true })
  }
}

export function getAuthorizedScope(): string {
  return authorized
}

export function getScopeGeneration(): number {
  return scopeGeneration
}

export function getSessionPurgeGen(scope: string, session: string): number {
  return sessionPurges.get(makeSessionKey(scope, session)) ?? 0
}

export function getSlotGeneration(scope: string, session: string, cacheKey: string): number {
  return slotOwnerGen.get(makeSlotKey(scope, session, cacheKey)) ?? 0
}

export function bumpSlotGeneration(scope: string, session: string, cacheKey: string): number {
  registerKnownSlot(scope, session, cacheKey)
  const slotKey = makeSlotKey(scope, session, cacheKey)
  const next = allocSlotGen(slotKey)
  slotFloorGen.set(slotKey, next)
  slotOutcomes.delete(slotKey)
  slotDataUris.delete(slotKey)
  slotPreviewFallback.delete(slotKey)
  return next
}

export function markSlotDeleted(scope: string, session: string, cacheKey: string): number {
  const slotKey = makeSlotKey(scope, session, cacheKey)
  const next = allocSlotGen(slotKey)
  slotFloorGen.set(slotKey, next)
  slotDataUris.delete(slotKey)
  slotPreviewFallback.delete(slotKey)
  const outcome: ResultImageSlotOutcome = { error: '图片不可用', revoked: true }
  slotOutcomes.set(slotKey, { gen: next, state: outcome })
  notifySlot(slotKey, outcome)
  return next
}

export function beginResultImageRequest(scope: string, session: string, id: string, thumbnail: boolean, turnID?: string, version?: string): ResultImageRequestToken {
  const validTurn = validTurnID(turnID)
  const ver = version?.trim() || undefined
  const cacheKey = resultImageCacheKey(id, thumbnail, validTurn, ver)
  const sessionKey = makeSessionKey(scope, session)
  const slotKey = makeSlotKey(scope, session, cacheKey)
  const itemKey = makeItemKey(scope, session, resultImageItemIdentity(id, validTurn))
  registerKnownSlot(scope, session, cacheKey)
  const slotGen = allocSlotGen(slotKey)
  slotOutcomes.delete(slotKey)
  const itemSeq = (itemSequences.get(itemKey) ?? 0) + 1
  itemSequences.set(itemKey, itemSeq)
  slotLatestItemSeq.set(slotKey, itemSeq)
  const token: ResultImageRequestToken = {
    scope,
    session,
    id,
    turnID: validTurn,
    version: ver,
    thumbnail,
    cacheKey,
    sessionKey,
    slotKey,
    itemKey,
    owner: scopeGeneration,
    purgeGen: sessionPurges.get(sessionKey) ?? 0,
    slotGen,
    itemSeq,
  }
  let active = slotActiveTokens.get(slotKey)
  if (!active) {
    active = new Set()
    slotActiveTokens.set(slotKey, active)
  }
  active.add(token)
  return token
}

export function finishResultImageRequest(token: ResultImageRequestToken, aborted: boolean) {
  const active = slotActiveTokens.get(token.slotKey)
  if (!active || !active.has(token)) return
  active.delete(token)
  if (active.size === 0) {
    slotActiveTokens.delete(token.slotKey)
    evictDataOutcomeIfIdle(token.slotKey)
  }
  if (!aborted || !isResultImageTokenScopeCurrent(token)) return
  if (token.slotGen !== slotOwnerGen.get(token.slotKey) || slotOutcomes.has(token.slotKey)) return

  const floor = slotFloorGen.get(token.slotKey) ?? 0
  const revokeSeq = itemRevokeSeq.get(token.itemKey) ?? 0
  let promoted: ResultImageRequestToken | undefined
  for (const cand of active) {
    if (cand.slotGen <= floor || cand.itemSeq <= revokeSeq) continue
    if (!promoted || cand.slotGen > promoted.slotGen) promoted = cand
  }
  if (promoted) {
    slotOwnerGen.set(token.slotKey, promoted.slotGen)
    slotLatestItemSeq.set(token.slotKey, promoted.itemSeq)
    return
  }
  slotLatestItemSeq.delete(token.slotKey)
  notifySlot(token.slotKey, { cancelled: true })
}

export function hasActiveSlotRequest(token: ResultImageRequestToken): boolean {
  if (!isResultImageTokenScopeCurrent(token)) return false
  const active = slotActiveTokens.get(token.slotKey)
  if (!active || active.size === 0) return false
  const ownerGen = slotOwnerGen.get(token.slotKey) ?? 0
  for (const cand of active) {
    if (cand !== token && cand.slotGen === ownerGen) return true
  }
  return false
}

export function isResultImageTokenScopeCurrent(token: ResultImageRequestToken): boolean {
  return Boolean(token.scope)
    && token.scope === authorized
    && token.owner === scopeGeneration
    && token.purgeGen === (sessionPurges.get(token.sessionKey) ?? 0)
}

export function isResultImageRequestValid(token: ResultImageRequestToken): { valid: boolean; revoked: boolean } {
  if (!isResultImageTokenScopeCurrent(token)) {
    return { valid: false, revoked: false }
  }
  const revokeSeq = itemRevokeSeq.get(token.itemKey) ?? 0
  if (token.itemSeq <= revokeSeq) {
    return { valid: false, revoked: true }
  }
  if (token.slotGen !== slotOwnerGen.get(token.slotKey)) {
    const successSeq = itemSuccessSeq.get(token.itemKey) ?? 0
    return { valid: false, revoked: revokeSeq > 0 && revokeSeq >= successSeq }
  }
  return { valid: true, revoked: false }
}

export function recordResultImageSuccess(token: ResultImageRequestToken, uri?: string) {
  if (!isResultImageTokenScopeCurrent(token)) return
  const prev = itemSuccessSeq.get(token.itemKey) ?? 0
  if (token.itemSeq > prev) {
    itemSuccessSeq.set(token.itemKey, token.itemSeq)
  }
  if (token.slotGen === slotOwnerGen.get(token.slotKey)) {
    slotFloorGen.set(token.slotKey, Math.max(slotFloorGen.get(token.slotKey) ?? 0, token.slotGen))
    if (uri) {
      slotPreviewFallback.delete(token.slotKey)
      const state: ResultImageSlotOutcome = { uri }
      if (token.thumbnail && uri.startsWith('data:')) {
        slotDataUris.set(token.slotKey, uri)
      }
      if (!uri.startsWith('data:') || hasOtherActiveSlotRequest(token)) {
        slotOutcomes.set(token.slotKey, { gen: token.slotGen, state })
      } else {
        slotOutcomes.delete(token.slotKey)
      }
      notifySlot(token.slotKey, state)
    }
  }
}

export function recordResultImageSlotOutcome(token: ResultImageRequestToken, state: ResultImageSlotOutcome) {
  if (!isResultImageTokenScopeCurrent(token)) return
  if (token.slotGen !== slotOwnerGen.get(token.slotKey)) return
  slotFloorGen.set(token.slotKey, Math.max(slotFloorGen.get(token.slotKey) ?? 0, token.slotGen))
  if (state.previewFallback) {
    slotPreviewFallback.add(token.slotKey)
  } else {
    slotPreviewFallback.delete(token.slotKey)
  }
  if (!state.uri?.startsWith('data:') || hasOtherActiveSlotRequest(token)) {
    slotOutcomes.set(token.slotKey, { gen: token.slotGen, state })
  } else {
    slotOutcomes.delete(token.slotKey)
  }
  notifySlot(token.slotKey, state)
}

export function tryRevokeResultImage(token: ResultImageRequestToken, error: string): RevokeResultImageDecision {
  if (!isResultImageTokenScopeCurrent(token)) {
    return { accepted: false, sameSlotSuperseded: false, deleteSelf: false, deleteOther: false, bumpOther: false, deleteSlots: [] }
  }
  const currentOwnerGen = slotOwnerGen.get(token.slotKey) ?? 0
  const sameSlotSuperseded = token.slotGen !== currentOwnerGen
  const successSeq = itemSuccessSeq.get(token.itemKey) ?? 0
  if (sameSlotSuperseded || token.itemSeq < successSeq) {
    return { accepted: false, sameSlotSuperseded, deleteSelf: false, deleteOther: false, bumpOther: false, deleteSlots: [] }
  }
  const prevRevoke = itemRevokeSeq.get(token.itemKey) ?? 0
  if (token.itemSeq > prevRevoke) {
    itemRevokeSeq.set(token.itemKey, token.itemSeq)
  }
  const selfNextGen = bumpSlotGeneration(token.scope, token.session, token.cacheKey)
  const revokedOutcome: ResultImageSlotOutcome = { error, revoked: true }
  slotOutcomes.set(token.slotKey, { gen: selfNextGen, state: revokedOutcome })
  notifySlot(token.slotKey, revokedOutcome)

  const otherCacheKey = resultImageCacheKey(token.id, !token.thumbnail, token.turnID, token.version)
  const siblingKeys = new Set<string>([
    otherCacheKey,
    resultImageCacheKey(token.id, true, token.turnID),
    resultImageCacheKey(token.id, false, token.turnID),
  ])
  const known = itemKnownSlots.get(token.itemKey)
  if (known) {
    for (const k of known) siblingKeys.add(k)
  }
  siblingKeys.delete(token.cacheKey)

  const deleteSlots: RevokeSlotTarget[] = [{ cacheKey: token.cacheKey, clearActive: true }]
  let bumpOther = true
  for (const sibKey of siblingKeys) {
    const sibSlotKey = makeSlotKey(token.scope, token.session, sibKey)
    const sibLatestSeq = slotLatestItemSeq.get(sibSlotKey) ?? 0
    const bumpSib = sibLatestSeq <= token.itemSeq
    if (sibKey === otherCacheKey) {
      bumpOther = bumpSib
    }
    if (bumpSib) {
      const sibNextGen = bumpSlotGeneration(token.scope, token.session, sibKey)
      slotOutcomes.set(sibSlotKey, { gen: sibNextGen, state: revokedOutcome })
      notifySlot(sibSlotKey, revokedOutcome)
    } else {
      // Even when a genuinely newer request is still active on a sibling slot,
      // we are deleting its disk files now, so clear any previously settled
      // file outcome and notify mounted views so none retain a deleted URI.
      slotOutcomes.delete(sibSlotKey)
      slotDataUris.delete(sibSlotKey)
      slotPreviewFallback.delete(sibSlotKey)
      notifySlot(sibSlotKey, { cleared: true })
    }
    deleteSlots.push({ cacheKey: sibKey, clearActive: bumpSib })
  }
  return { accepted: true, sameSlotSuperseded: false, deleteSelf: true, deleteOther: true, bumpOther, deleteSlots }
}

export function notifyResultImageFileEvicted(scope: string, evictedUri: string) {
  if (!scope || !evictedUri) return
  const prefix = `${scope}\0`
  for (const [k, entry] of slotOutcomes) {
    if (k.startsWith(prefix) && entry.state.uri === evictedUri) {
      slotOutcomes.delete(k)
    }
  }
  const pending: ((outcome: ResultImageSlotOutcome) => void)[] = []
  for (const [k, listeners] of slotListeners) {
    if (k.startsWith(prefix)) {
      for (const listener of listeners) pending.push(listener)
    }
  }
  for (const listener of pending) {
    listener({ evictedUri })
  }
}

export function retainResultImageSlot(scope: string, session: string, cacheKey: string): () => void {
  if (!scope || scope !== authorized) return () => {}
  registerKnownSlot(scope, session, cacheKey)
  const owner = scopeGeneration
  const slotKey = makeSlotKey(scope, session, cacheKey)
  slotMountRefs.set(slotKey, (slotMountRefs.get(slotKey) ?? 0) + 1)
  let released = false
  return () => {
    if (released) return
    released = true
    if (scope !== authorized || owner !== scopeGeneration) return
    const next = (slotMountRefs.get(slotKey) ?? 0) - 1
    if (next > 0) {
      slotMountRefs.set(slotKey, next)
    } else {
      slotMountRefs.delete(slotKey)
      evictDataOutcomeIfIdle(slotKey)
    }
  }
}

export function wasResultImagePreviewFallback(scope: string, session: string, cacheKey: string): boolean {
  if (!scope || scope !== authorized) return false
  return slotPreviewFallback.has(makeSlotKey(scope, session, cacheKey))
}

export function readMountedResultImageDataUri(scope: string, session: string, cacheKey: string): string | undefined {
  if (!scope || scope !== authorized) return undefined
  const slotKey = makeSlotKey(scope, session, cacheKey)
  const active = slotActiveTokens.get(slotKey)
  const listeners = slotListeners.get(slotKey)
  const mountRefs = slotMountRefs.get(slotKey) ?? 0
  if ((!active || active.size === 0) && (!listeners || listeners.size === 0) && mountRefs === 0) {
    slotDataUris.delete(slotKey)
    return undefined
  }
  return slotDataUris.get(slotKey)
}

export function getResultImageSlotOutcome(token: ResultImageRequestToken): ResultImageSlotOutcome | undefined {
  if (!isResultImageTokenScopeCurrent(token)) return undefined
  return slotOutcomes.get(token.slotKey)?.state
}

export function subscribeResultImageSlotKey(
  scope: string,
  session: string,
  cacheKey: string,
  signal: AbortSignal,
  listener: (outcome: ResultImageSlotOutcome) => void,
): () => void {
  if (signal.aborted || !scope || scope !== authorized) return () => {}
  registerKnownSlot(scope, session, cacheKey)
  const slotKey = makeSlotKey(scope, session, cacheKey)
  let set = slotListeners.get(slotKey)
  if (!set) {
    set = new Set()
    slotListeners.set(slotKey, set)
  }
  set.add(listener)
  const cleanup = () => {
    const current = slotListeners.get(slotKey)
    if (!current) return
    current.delete(listener)
    if (current.size === 0) {
      slotListeners.delete(slotKey)
      evictDataOutcomeIfIdle(slotKey)
    }
    signal.removeEventListener('abort', cleanup)
  }
  signal.addEventListener('abort', cleanup, { once: true })
  return cleanup
}

export function subscribeResultImageSlot(
  token: ResultImageRequestToken,
  signal: AbortSignal,
  listener: (outcome: ResultImageSlotOutcome) => void,
  cacheKeyOverride?: string,
): () => void {
  if (signal.aborted || !isResultImageTokenScopeCurrent(token)) return () => {}
  return subscribeResultImageSlotKey(token.scope, token.session, cacheKeyOverride ?? token.cacheKey, signal, listener)
}
