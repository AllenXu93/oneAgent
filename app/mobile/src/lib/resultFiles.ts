import { uuid } from 'expo'
import { Directory, File, Paths } from 'expo-file-system'
import { isAvailableAsync, shareAsync } from 'expo-sharing'

import { dataUriImageInfo } from './imageZoom'
import { fileName, imageExtension, isSha256Hex, parseResultImageCacheKey, resultImageContentTag, resultImageItemIdentity, sha256Base64, type ResultContent } from './results'
import {
  activateResultImageScope,
  beginResultImageRequest,
  bumpSlotGeneration,
  clearResultImageScope,
  finishResultImageRequest,
  getAuthorizedScope,
  getResultImageSlotOutcome,
  getScopeGeneration,
  getSessionPurgeGen,
  getSlotGeneration,
  hasActiveSlotRequest,
  isResultImageRequestValid,
  isResultImageTokenScopeCurrent,
  markSlotDeleted,
  notifyResultImageFileEvicted,
  recordResultImageSlotOutcome,
  recordResultImageSuccess,
  retainResultImageSlot,
  subscribeResultImageSlot,
  subscribeResultImageSlotKey,
  tryRevokeResultImage,
  wasResultImagePreviewFallback,
  type ResultImageRequestToken,
  type ResultImageSlotOutcome,
  type SaveResultImageOutcome,
} from './resultImageState'

export {
  beginResultImageRequest,
  finishResultImageRequest,
  getResultImageSlotOutcome,
  hasActiveSlotRequest,
  isResultImageRequestValid,
  isResultImageTokenScopeCurrent,
  recordResultImageSlotOutcome,
  recordResultImageSuccess,
  retainResultImageSlot,
  subscribeResultImageSlot,
  subscribeResultImageSlotKey,
  wasResultImagePreviewFallback,
  type ResultImageRequestToken,
  type ResultImageSlotOutcome,
  type SaveResultImageOutcome,
}

const maxCacheBytes = 128 * 1024 * 1024
const root = () => new Directory(Paths.cache, 'oneAgent-results')
const scopeDir = (scope: string) => new Directory(root(), scope)
const sessionDir = (scope: string, session: string) => new Directory(scopeDir(scope), digest(session))
const digest = (value: string) => uuid.v5(value, uuid.namespace.url)

interface ActiveSlotWrite {
  uri: string
  gen: number
  owner: number
  purgeGen: number
  waiters: number
  promise: Promise<SaveResultImageOutcome>
}
const activeSlots = new Map<string, ActiveSlotWrite>()
const lastUsed = new Map<string, number>()
// Size is an upper bound between evictions. External deletions and revocations
// can reduce it. Only writes in this adapter can grow a session directory.
const directoryBytes = new Map<string, number>()
let measuredScope = ''

export function activateResultFiles(scope: string) {
  if (activateResultImageScope(scope)) {
    measuredScope = ''
    directoryBytes.clear()
    lastUsed.clear()
    activeSlots.clear()
  }
  if (!scope) return
  try {
    const parent = root()
    if (parent.exists) for (const dir of parent.list()) {
      if (dir.name !== scope) {
        dir.delete()
      } else if (dir instanceof Directory) {
        // Purge pre-upgrade un-prefixed cache files (missing `${itemStem}_`)
        // so cold-restart 404 revocations can never leave legacy versions behind.
        for (const sessDir of dir.list()) {
          if (!(sessDir instanceof Directory)) continue
          for (const entry of sessDir.list()) {
            if (entry instanceof File && !entry.name.includes('_') && !entry.name.endsWith('.tmp') && resultImageExtensions.some(ext => entry.name.endsWith('.' + ext))) {
              lastUsed.delete(entry.uri)
              entry.delete()
            }
          }
        }
      }
    }
  } catch { /* Cache cleanup must not prevent a connection. */ }
}

export function clearResultFiles(scope: string, session?: string) {
  clearResultImageScope(scope, session)
  try {
    const dir = session === undefined ? scopeDir(scope) : sessionDir(scope, session)
    for (const uri of lastUsed.keys()) if (uri.startsWith(dir.uri + '/')) lastUsed.delete(uri)
    for (const slotKey of activeSlots.keys()) if (slotKey === dir.uri || slotKey.startsWith(dir.uri + ':') || slotKey.startsWith(dir.uri + '/')) activeSlots.delete(slotKey)
    if (dir.exists) dir.delete()
    directoryBytes.delete(dir.uri)
  } catch { /* A storage error must not prevent credentials from changing. */ }
}

function evict(scope: string, changed: Directory, kept: string) {
  const filesIn = (dir: Directory) => dir.list()
    .filter((entry): entry is File => entry instanceof File && !entry.name.endsWith('.tmp'))
  const measure = (dir: Directory) => {
    const files = filesIn(dir).map(file => ({ file, bytes: file.size ?? 0, dir: dir.uri }))
    directoryBytes.set(dir.uri, files.reduce((total, item) => total + item.bytes, 0))
    return files
  }
  if (measuredScope === scope) {
    measure(changed)
    let total = 0
    for (const size of directoryBytes.values()) total += size
    if (total <= maxCacheBytes) return
  }

  // Recheck actual usage before deleting. Only the first write or a full
  // budget visits other conversations, and sorting is reserved for overflow.
  measuredScope = ''
  directoryBytes.clear()
  const entries = scopeDir(scope).list().flatMap(dir => dir instanceof Directory ? measure(dir) : [])
  measuredScope = scope
  if (entries.reduce((total, entry) => total + entry.bytes, 0) <= maxCacheBytes) return
  const recent = entries.map(entry => ({
    ...entry, used: lastUsed.get(entry.file.uri) ?? entry.file.modificationTime ?? 0,
  })).sort((a, b) => b.used - a.used)
  let remaining = maxCacheBytes - (recent.find(entry => entry.file.uri === kept)?.bytes ?? 0)
  for (const { file, bytes, dir } of recent) {
    if (file.uri === kept) continue
    remaining -= bytes
    if (remaining < 0) {
      file.delete()
      directoryBytes.set(dir, (directoryBytes.get(dir) ?? 0) - bytes)
      lastUsed.delete(file.uri)
      notifyResultImageFileEvicted(scope, file.uri)
    }
  }
}

const resultImageExtensions = ['png', 'jpg', 'gif', 'anim.webp', 'static.webp', 'webp', 'bmp'] as const

function isResultImageFile(name: string, stem: string): boolean {
  if (name.endsWith('.tmp')) return false
  if (!name.startsWith(stem + '-') && !name.startsWith(stem + '.')) return false
  return resultImageExtensions.some(ext => name.endsWith('.' + ext))
}

function findFiles(entries: (Directory | File)[], stem: string): File[] {
  return entries.filter((entry): entry is File => entry instanceof File && isResultImageFile(entry.name, stem))
}

function keyStems(key: string): { primary: string; legacy?: string } {
  const slotStem = digest(key)
  const parsed = parseResultImageCacheKey(key)
  if (!parsed) return { primary: slotStem }
  const itemStem = digest(resultImageItemIdentity(parsed.id, parsed.turnID))
  return { primary: `${itemStem}_${slotStem}`, legacy: slotStem }
}

function find(scope: string, session: string, key: string): File | undefined {
  if (!scope || scope !== getAuthorizedScope()) return undefined
  const dir = sessionDir(scope, session)
  if (!dir.exists) return undefined
  const { primary: stem } = keyStems(key)
  const entries = dir.list()
  const candidates = findFiles(entries, stem)
    .filter(file => file.exists && (file.size ?? 0) > 0)
    .sort((a, b) => (lastUsed.get(b.uri) ?? b.modificationTime ?? 0) - (lastUsed.get(a.uri) ?? a.modificationTime ?? 0))
  if (candidates.length > 0) return candidates[0]
  for (const ext of resultImageExtensions) {
    const file = new File(dir, stem + '.' + ext)
    if (file.exists && (file.size ?? 0) > 0) return file
  }
  // Messages can lack the panel's version. Only share originals with a
  // verified digest, and never guess between versions of the same occurrence.
  const parsed = parseResultImageCacheKey(key)
  if (!parsed?.turnID || parsed.thumbnail || (parsed.version && !isSha256Hex(parsed.version))) return undefined
  const prefix = digest(resultImageItemIdentity(parsed.id, parsed.turnID)) + '_'
  let match: File | undefined
  const expected = parsed.version?.toLowerCase()
  let matchedVersion: string | undefined
  for (const file of entries) {
    if (!(file instanceof File) || !file.name.startsWith(prefix)) continue
    const sha = /-full-([a-f0-9]{64})\./.exec(file.name)?.[1]
    if (!sha || (expected && sha !== expected) || !file.exists || !file.size) continue
    if (matchedVersion && sha !== matchedVersion) return undefined
    match = file
    matchedVersion = sha
  }
  return match
}

export function readResultImage(scope: string, session: string, key: string): string | undefined {
  try {
    const uri = find(scope, session, key)?.uri
    if (uri) lastUsed.set(uri, Date.now())
    return uri
  } catch { return undefined }
}

function deleteStemFiles(dir: Directory, stem: string, keepURI?: string) {
  if (!dir.exists) return
  for (const file of findFiles(dir.list(), stem)) {
    if (keepURI && file.uri === keepURI) continue
    if (!file.exists) continue
    lastUsed.delete(file.uri)
    file.delete()
  }
  for (const ext of resultImageExtensions) {
    const file = new File(dir, stem + '.' + ext)
    if (keepURI && file.uri === keepURI) continue
    if (!file.exists) continue
    lastUsed.delete(file.uri)
    file.delete()
  }
}

function deleteKeyFilesOnly(scope: string, session: string, key: string, clearActive: boolean) {
  try {
    if (!scope || scope !== getAuthorizedScope()) return
    const dir = sessionDir(scope, session)
    const { primary, legacy } = keyStems(key)
    if (clearActive) {
      activeSlots.delete(dir.uri + ':' + primary)
      if (legacy) activeSlots.delete(dir.uri + ':' + legacy)
    }
    if (!dir.exists) return
    deleteStemFiles(dir, primary)
    if (legacy) deleteStemFiles(dir, legacy)
  } catch { /* The failed request still hides this image. */ }
}

function deleteItemPrefixFiles(scope: string, session: string, id: string, turnID?: string) {
  try {
    if (!scope || scope !== getAuthorizedScope()) return
    const dir = sessionDir(scope, session)
    const prefix = digest(resultImageItemIdentity(id, turnID)) + '_'
    if (!dir.exists) return
    for (const entry of dir.list()) {
      if (entry instanceof File && !entry.name.endsWith('.tmp') && resultImageExtensions.some(ext => entry.name.endsWith('.' + ext)) &&
        (entry.name.startsWith(prefix) || !entry.name.includes('_'))) {
        if (!entry.exists) continue
        lastUsed.delete(entry.uri)
        entry.delete()
      }
    }
  } catch { /* The failed request still hides this image. */ }
}

export function deleteResultImage(scope: string, session: string, key: string) {
  try {
    if (!scope || scope !== getAuthorizedScope()) return
    markSlotDeleted(scope, session, key)
    deleteKeyFilesOnly(scope, session, key, true)
  } catch { /* The failed request still hides this image. */ }
}

export function revokeResultImage(token: ResultImageRequestToken, error: string): { accepted: boolean; sameSlotSuperseded: boolean } {
  const decision = tryRevokeResultImage(token, error)
  if (!decision.accepted) return { accepted: false, sameSlotSuperseded: decision.sameSlotSuperseded }
  for (const target of decision.deleteSlots) {
    deleteKeyFilesOnly(token.scope, token.session, target.cacheKey, target.clearActive)
  }
  deleteItemPrefixFiles(token.scope, token.session, token.id, token.turnID)
  return { accepted: true, sameSlotSuperseded: false }
}

export async function saveResultImageWithToken(
  scope: string,
  session: string,
  key: string,
  content: ResultContent,
  signal: AbortSignal,
  token?: ResultImageRequestToken,
): Promise<SaveResultImageOutcome> {
  const ext = imageExtension(content.mime)
  if (!ext || !content.data || !scope || scope !== getAuthorizedScope() || signal.aborted) {
    if (token) {
      const check = isResultImageRequestValid(token)
      return { status: 'invalidated', revoked: check.revoked }
    }
    return { status: 'invalidated', revoked: false }
  }
  if (token) {
    const check = isResultImageRequestValid(token)
    if (!check.valid) return { status: 'invalidated', revoked: check.revoked }
  }

  let suffix = ext
  if (ext === 'webp') {
    const info = dataUriImageInfo(`data:${content.mime};base64,${content.data}`)
    suffix = info?.animated === false ? 'static.webp' : 'anim.webp'
  }
  const dir = sessionDir(scope, session)
  const { primary: stem } = keyStems(key)
  const parsed = parseResultImageCacheKey(key)
  // The loader already verified the requested SHA-256 for versioned originals.
  let sha: string | undefined
  if (parsed?.turnID && !parsed.thumbnail && (!parsed.version || isSha256Hex(parsed.version))) {
    sha = token && parsed.version ? parsed.version.toLowerCase() : sha256Base64(content.data)
    if (!sha || (parsed.version && sha !== parsed.version.toLowerCase()) ||
      (isSha256Hex(content.version) && sha !== content.version?.trim().toLowerCase())) {
      throw new Error('图片版本已更新，请重新查看')
    }
  }
  const tag = sha ? `full-${sha}` : resultImageContentTag(content.mime, content.data)
  const file = new File(dir, `${stem}-${tag}.${suffix}`)
  const activeKey = dir.uri + ':' + stem
  const generation = getSessionPurgeGen(scope, session)
  const owner = getScopeGeneration()
  const currentKeyGen = getSlotGeneration(scope, session, key)

  const stillValid = (writeGen: number): { valid: boolean; revoked: boolean } => {
    if (token) return isResultImageRequestValid(token)
    const ok = scope === getAuthorizedScope()
      && owner === getScopeGeneration()
      && generation === getSessionPurgeGen(scope, session)
      && writeGen === getSlotGeneration(scope, session, key)
    return { valid: ok, revoked: false }
  }

  if (!token) {
    const active = activeSlots.get(activeKey)
    if (active && active.uri === file.uri && active.gen === currentKeyGen && active.owner === owner && active.purgeGen === generation) {
      active.waiters++
      const onAbort = () => { active.waiters-- }
      signal.addEventListener('abort', onAbort, { once: true })
      try {
        const res = await active.promise
        return signal.aborted ? { status: 'invalidated', revoked: false } : res
      } finally {
        signal.removeEventListener('abort', onAbort)
        if (!signal.aborted) active.waiters--
      }
    }
  }

  const writeGen = token ? token.slotGen : bumpSlotGeneration(scope, session, key)
  try {
    if (file.exists && (file.size ?? 0) > 0) {
      const check = stillValid(writeGen)
      if (!check.valid) return { status: 'invalidated', revoked: check.revoked }
      deleteStemFiles(dir, stem, file.uri)
      lastUsed.set(file.uri, Date.now())
      if (token) recordResultImageSuccess(token, file.uri)
      return { status: 'saved', uri: file.uri }
    }
  } catch {
    const check = stillValid(writeGen)
    return check.valid ? { status: 'fallback' } : { status: 'invalidated', revoked: check.revoked }
  }

  const entry: ActiveSlotWrite = {
    uri: file.uri, gen: writeGen, owner, purgeGen: generation, waiters: 1,
    promise: Promise.resolve({ status: 'invalidated', revoked: false }),
  }
  const write = (async (): Promise<SaveResultImageOutcome> => {
    const temp = new File(dir, stem + '-' + uuid.v4() + '.tmp')
    try {
      dir.create({ intermediates: true, idempotent: true })
      temp.create()
      await temp.write(content.data, { encoding: 'base64' })
      if (entry.waiters <= 0) {
        const check = stillValid(writeGen)
        return { status: 'invalidated', revoked: check.revoked }
      }
      const check = stillValid(writeGen)
      if (!check.valid) {
        return { status: 'invalidated', revoked: check.revoked }
      }
      // Readers see only a complete image, even when two views request it.
      temp.moveSync(file, { overwrite: true })
      deleteStemFiles(dir, stem, file.uri)
      lastUsed.set(file.uri, Date.now())
      evict(scope, dir, file.uri)
      if (token) recordResultImageSuccess(token, file.uri)
      return { status: 'saved', uri: file.uri }
    } catch {
      const check = stillValid(writeGen)
      return check.valid ? { status: 'fallback' } : { status: 'invalidated', revoked: check.revoked }
    } finally {
      if (temp.uri !== file.uri && temp.exists) temp.delete()
    }
  })()
  entry.promise = write
  activeSlots.set(activeKey, entry)
  const onAbort = () => { entry.waiters-- }
  signal.addEventListener('abort', onAbort, { once: true })
  try {
    const res = await write
    if (signal.aborted) {
      const check = stillValid(writeGen)
      return { status: 'invalidated', revoked: check.revoked }
    }
    return res
  } finally {
    signal.removeEventListener('abort', onAbort)
    if (!signal.aborted) entry.waiters--
    if (activeSlots.get(activeKey) === entry) activeSlots.delete(activeKey)
  }
}

export async function saveResultImage(scope: string, session: string, key: string, content: ResultContent, signal: AbortSignal): Promise<string | undefined> {
  const res = await saveResultImageWithToken(scope, session, key, content, signal)
  return res.status === 'saved' ? res.uri : undefined
}

export async function exportResultFile(scope: string, content: ResultContent, signal: AbortSignal) {
  if (signal.aborted || !scope || scope !== getAuthorizedScope()) return
  if (!await isAvailableAsync()) throw new Error('设备无法打开分享菜单')
  if (signal.aborted || scope !== getAuthorizedScope()) return
  const dir = new Directory(scopeDir(scope), 'share-' + uuid.v4())
  try {
    dir.create({ intermediates: true, idempotent: true })
    const file = new File(dir, fileName(content.name))
    file.create()
    await file.write(content.data, { encoding: 'base64' })
    if (!signal.aborted && scope === getAuthorizedScope()) {
      await shareAsync(file.uri, { mimeType: content.mime, dialogTitle: '保存文件' })
    }
  } finally {
    if (dir.exists) dir.delete()
  }
}
