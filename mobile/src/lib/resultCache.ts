import { readCache, writeCache, deleteResultCache } from './cache'
import { clearResultFiles } from './resultFiles'
import type { ReviewFile, ReviewPatch, TurnResult, TurnResultUpdate } from './results'

const key = (session: string, ...parts: (string | number)[]) => JSON.stringify(session) + ':' + JSON.stringify(parts)

export const readResult = (scope: string, session: string, turn: string) =>
  readCache<TurnResult>(scope, 'result', key(session, turn))

export function saveResult(scope: string, session: string, turn: string, value: TurnResult) {
  const { summary } = value.review
  writeCache(scope, 'result', { review: { summary }, images: value.images, artifacts: value.artifacts }, key(session, turn), 160)
}

export const readReview = (scope: string, session: string, turn: string, version: string, file: string, offset: number) =>
  readCache<CachedReview>(scope, 'review', key(session, turn, version, file, offset))

export interface CachedReview {
  files?: ReviewFile[]
  patch?: ReviewPatch
  has_more?: boolean
  next_offset?: number
}

export function saveReview(scope: string, session: string, turn: string, version: string, file: string, offset: number, value: CachedReview) {
  writeCache(scope, 'review', { files: value.files, patch: value.patch, has_more: value.has_more, next_offset: value.next_offset },
    key(session, turn, version, file, offset), 64)
}

export function purgeResults(scope: string, session: string) {
  deleteResultCache(scope, session)
  clearResultFiles(scope, session)
}

export function mergeResults(current: ReadonlyMap<string, TurnResult>, updates: TurnResultUpdate[]) {
  const next = new Map(current)
  for (const { turn_id, result } of updates) {
    next.delete(turn_id)
    next.set(turn_id, result)
  }
  while (next.size > 160) {
    const oldest = next.keys().next()
    if (!oldest.done) next.delete(oldest.value)
  }
  return next
}
