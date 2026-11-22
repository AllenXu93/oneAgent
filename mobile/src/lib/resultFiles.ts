import { uuid } from 'expo'
import { Directory, File, Paths } from 'expo-file-system'
import { isAvailableAsync, shareAsync } from 'expo-sharing'

import { fileName, imageExtension, type ResultContent } from './results'

const maxCacheBytes = 128 * 1024 * 1024
const root = () => new Directory(Paths.cache, 'oneAgent-results')
const scopeDir = (scope: string) => new Directory(root(), scope)
const sessionDir = (scope: string, session: string) => new Directory(scopeDir(scope), digest(session))
const digest = (value: string) => uuid.v5(value, uuid.namespace.url)
let authorized = ''
let scopeGeneration = 0
const inFlight = new Map<string, Promise<string | undefined>>()
const purges = new Map<string, number>()
const lastUsed = new Map<string, number>()

export function activateResultFiles(scope: string) {
  if (scope !== authorized) {
    scopeGeneration++
    lastUsed.clear()
    purges.clear()
  }
  authorized = scope
  if (!scope) return
  try {
    const parent = root()
    if (parent.exists) for (const dir of parent.list()) {
      if (dir.name !== scope) dir.delete()
    }
  } catch { /* Cache cleanup must not prevent a connection. */ }
}

export function clearResultFiles(scope: string, session?: string) {
  if (session === undefined && scope === authorized) {
    authorized = ''
    scopeGeneration++
  }
  const dir = session === undefined ? scopeDir(scope) : sessionDir(scope, session)
  if (session !== undefined) purges.set(dir.uri, (purges.get(dir.uri) ?? 0) + 1)
  try {
    for (const uri of lastUsed.keys()) if (uri.startsWith(dir.uri + '/')) lastUsed.delete(uri)
    if (dir.exists) dir.delete()
  } catch { /* A storage error must not prevent credentials from changing. */ }
}

function evict(scope: string, kept: string) {
  const parent = scopeDir(scope)
  const entries = parent.list().flatMap(dir => dir instanceof Directory ? dir.list() : [])
    .filter((entry): entry is File => entry instanceof File && !entry.name.endsWith('.tmp'))
    .sort((a, b) => (lastUsed.get(b.uri) ?? b.modificationTime ?? 0) - (lastUsed.get(a.uri) ?? a.modificationTime ?? 0))
  let remaining = maxCacheBytes - (entries.find(entry => entry.uri === kept)?.size ?? 0)
  for (const file of entries) {
    if (file.uri === kept) continue
    remaining -= file.size ?? 0
    if (remaining < 0) {
      file.delete()
      lastUsed.delete(file.uri)
    }
  }
}

function find(scope: string, session: string, key: string): File | undefined {
  if (!scope || scope !== authorized) return undefined
  const dir = sessionDir(scope, session)
  if (!dir.exists) return undefined
  for (const ext of ['png', 'jpg', 'gif', 'webp', 'bmp']) {
    const file = new File(dir, digest(key) + '.' + ext)
    if (file.exists && (file.size ?? 0) > 0) return file
  }
  return undefined
}

export function readResultImage(scope: string, session: string, key: string): string | undefined {
  try {
    const uri = find(scope, session, key)?.uri
    if (uri) lastUsed.set(uri, Date.now())
    return uri
  } catch { return undefined }
}

export function deleteResultImage(scope: string, session: string, key: string) {
  try {
    const file = find(scope, session, key)
    if (!file) return
    lastUsed.delete(file.uri)
    file.delete()
  } catch { /* The failed request still hides this image. */ }
}

export async function saveResultImage(scope: string, session: string, key: string, content: ResultContent, signal: AbortSignal): Promise<string | undefined> {
  const ext = imageExtension(content.mime)
  if (!ext || !content.data || !scope || scope !== authorized || signal.aborted) return undefined
  const dir = sessionDir(scope, session)
  const file = new File(dir, digest(key) + '.' + ext)
  if (file.exists && (file.size ?? 0) > 0) return file.uri
  const generation = purges.get(dir.uri) ?? 0
  const owner = scopeGeneration
  const pendingKey = file.uri + ':' + owner + ':' + generation
  const pending = inFlight.get(pendingKey)
  if (pending) return pending
  const write = (async () => {
    const temp = new File(dir, digest(key) + '-' + uuid.v4() + '.tmp')
    try {
      dir.create({ intermediates: true, idempotent: true })
      temp.create()
      await temp.write(content.data, { encoding: 'base64' })
      if (signal.aborted || scope !== authorized || owner !== scopeGeneration || generation !== (purges.get(dir.uri) ?? 0)) return undefined
      // Readers see only a complete image, even when two views request it.
      temp.moveSync(file, { overwrite: true })
      lastUsed.set(file.uri, Date.now())
      evict(scope, file.uri)
      return file.uri
    } finally {
      if (temp.uri !== file.uri && temp.exists) temp.delete()
    }
  })()
  inFlight.set(pendingKey, write)
  try {
    return await write
  } finally {
    inFlight.delete(pendingKey)
  }
}

export async function exportResultFile(scope: string, content: ResultContent, signal: AbortSignal) {
  if (signal.aborted || !scope || scope !== authorized) return
  if (!await isAvailableAsync()) throw new Error('设备无法打开分享菜单')
  if (signal.aborted || scope !== authorized) return
  const dir = new Directory(scopeDir(scope), 'share-' + uuid.v4())
  try {
    dir.create({ intermediates: true, idempotent: true })
    const file = new File(dir, fileName(content.name))
    file.create()
    await file.write(content.data, { encoding: 'base64' })
    if (!signal.aborted && scope === authorized) {
      await shareAsync(file.uri, { mimeType: content.mime, dialogTitle: '保存文件' })
    }
  } finally {
    if (dir.exists) dir.delete()
  }
}
