import type { Session, StreamWindow, TranscriptView } from './api'
import { openCacheDatabase } from './cacheDatabase'

type Database = Awaited<ReturnType<typeof openCacheDatabase>>
type CacheKind = 'sessions' | 'history' | 'machines' | 'catalog' | 'workspaces' | 'result' | 'review'

let database: Promise<Database> | undefined
let queue: Promise<unknown> = Promise.resolve()
const blocked = new Set<string>()

function withCacheDatabase<T>(work: (db: Database) => Promise<T>): Promise<T | undefined> {
  const result = queue.then(async () => {
    database ??= openCacheDatabase().catch((error: unknown) => {
      database = undefined
      throw error
    })
    const db = await database
    return db ? work(db) : undefined
  }).catch(() => undefined)
  queue = result
  return result
}

export function activateCache(scope: string) {
  if (!scope) return
  blocked.delete(scope)
  void withCacheDatabase(async db => {
    await db.runAsync('DELETE FROM cache WHERE scope <> ?', scope)
  })
}

export function clearCache(scope: string) {
  if (!scope) return Promise.resolve()
  blocked.add(scope)
  return withCacheDatabase(async db => {
    await db.runAsync('DELETE FROM cache WHERE scope = ?', scope)
  })
}

export function readCache<T>(scope: string, kind: CacheKind, key = ''): Promise<T | undefined> {
  if (!scope || blocked.has(scope)) return Promise.resolve(undefined)
  return withCacheDatabase(async db => {
    if (blocked.has(scope)) return undefined
    const row = await db.getFirstAsync<{ value: string }>(
      'SELECT value FROM cache WHERE scope = ? AND kind = ? AND key = ?', scope, kind, key,
    )
    if (row && (kind === 'result' || kind === 'review')) {
      await db.runAsync('UPDATE cache SET touched = ? WHERE scope = ? AND kind = ? AND key = ?', Date.now(), scope, kind, key)
    }
    return row ? JSON.parse(row.value) as T : undefined
  })
}

export function writeCache(scope: string, kind: CacheKind, value: unknown, key = '', limit = 1) {
  if (!scope || blocked.has(scope)) return
  const data = JSON.stringify(value)
  if (data.length > 2_000_000) return
  void withCacheDatabase(async db => {
    if (blocked.has(scope)) return
    await db.withExclusiveTransactionAsync(async tx => {
      await tx.runAsync(
        `INSERT INTO cache(scope, kind, key, value, touched) VALUES (?, ?, ?, ?, ?)
         ON CONFLICT(scope, kind, key) DO UPDATE SET value = excluded.value, touched = excluded.touched`,
        scope, kind, key, data, Date.now(),
      )
      await tx.runAsync(
        `DELETE FROM cache WHERE scope = ? AND kind = ? AND key IN (
           SELECT key FROM cache WHERE scope = ? AND kind = ? ORDER BY touched DESC LIMIT -1 OFFSET ?
         )`, scope, kind, scope, kind, limit,
      )
    })
  })
}

export function deleteCache(scope: string, kind: CacheKind, key = '') {
  if (!scope || blocked.has(scope)) return
  void withCacheDatabase(async db => {
    await db.runAsync('DELETE FROM cache WHERE scope = ? AND kind = ? AND key = ?', scope, kind, key)
  })
}

export function deleteResultCache(scope: string, session: string) {
  if (!scope || blocked.has(scope)) return
  const prefix = JSON.stringify(session) + ':'
  void withCacheDatabase(async db => {
    await db.runAsync(
      "DELETE FROM cache WHERE scope = ? AND kind IN ('result', 'review') AND substr(key, 1, ?) = ?",
      scope, prefix.length, prefix,
    )
  })
}

export interface CachedConversation {
  row?: Session
  transcript: StreamWindow
}

export const historyKey = (session: string, view: TranscriptView) => JSON.stringify([session, view])

export function saveConversation(scope: string, session: string, view: TranscriptView, value: CachedConversation) {
  writeCache(scope, 'history', {
    row: value.row,
    transcript: {
      ...value.transcript,
      events: value.transcript.events.slice(-200),
      checkpoint: value.transcript.events.length > 200 ? undefined : value.transcript.checkpoint,
      previous_cursor: value.transcript.events.length > 200 ? undefined : value.transcript.previous_cursor,
    },
  }, historyKey(session, view), 24)
}
