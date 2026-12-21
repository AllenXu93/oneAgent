import { ApiError, errorMessage, refOf, type Ref } from './api'
import { imageExtension, isSha256Hex, resultImageCacheKey, sha256Base64, validTurnID, type ResultContent } from './results'
import type { ResultImageRequestToken, ResultImageSlotOutcome, SaveResultImageOutcome } from './resultImageState'

export interface ResultImageState {
  uri?: string
  error?: string
  offline?: boolean
  loading?: boolean
  previewFallback?: boolean
}

export interface RevokeResult {
  accepted: boolean
  sameSlotSuperseded: boolean
}

export interface ResultImageLoaderDeps {
  fetchAttachment: (
    gateway: string,
    token: string,
    session: Ref,
    id: string,
    thumbnail: boolean,
    signal: AbortSignal,
    turnID?: string,
  ) => Promise<ResultContent>
  purgeResults: (scope: string, session: string) => void
  readResultImage: (scope: string, session: string, key: string) => string | undefined
  beginResultImageRequest: (scope: string, session: string, id: string, thumbnail: boolean, turnID?: string, version?: string) => ResultImageRequestToken
  finishResultImageRequest: (token: ResultImageRequestToken, aborted: boolean) => void
  hasActiveSlotRequest: (token: ResultImageRequestToken) => boolean
  isResultImageTokenScopeCurrent: (token: ResultImageRequestToken) => boolean
  isResultImageRequestValid: (token: ResultImageRequestToken) => { valid: boolean; revoked: boolean }
  saveResultImageWithToken: (
    scope: string,
    session: string,
    key: string,
    content: ResultContent,
    signal: AbortSignal,
    token: ResultImageRequestToken,
  ) => Promise<SaveResultImageOutcome>
  revokeResultImage: (token: ResultImageRequestToken, error: string) => RevokeResult
  recordResultImageSuccess: (token: ResultImageRequestToken, uri?: string) => void
  recordResultImageSlotOutcome: (token: ResultImageRequestToken, state: ResultImageSlotOutcome) => void
  getResultImageSlotOutcome: (token: ResultImageRequestToken) => ResultImageSlotOutcome | undefined
  subscribeResultImageSlot: (
    token: ResultImageRequestToken,
    signal: AbortSignal,
    listener: (outcome: ResultImageSlotOutcome) => void,
    cacheKeyOverride?: string,
  ) => () => void
  subscribeResultImageSlotKey?: (
    scope: string,
    session: string,
    cacheKey: string,
    signal: AbortSignal,
    listener: (outcome: ResultImageSlotOutcome) => void,
  ) => () => void
  wasResultImagePreviewFallback?: (scope: string, session: string, cacheKey: string) => boolean
}

export interface LoadResultImageParams {
  gateway: string
  token: string
  scope: string
  session: Ref
  id: string
  turnID?: string
  version?: string
  thumbnail: boolean
  online?: boolean
  retainedPreviewFallback?: boolean
  signal: AbortSignal
  onState: (value: ResultImageState) => void
  deps: ResultImageLoaderDeps
}

const maxSupersededRetries = 2

export async function loadResultImage(params: LoadResultImageParams, retryCount = 0): Promise<void> {
  const { gateway, token, scope, session, id, thumbnail, online = true, retainedPreviewFallback, signal, onState, deps } = params
  const turnID = validTurnID(params.turnID)
  const expectedVersion = params.version?.trim() || undefined
  const ref = refOf(session)
  const cachedKey = resultImageCacheKey(id, thumbnail, turnID, expectedVersion)
  const previewKey = resultImageCacheKey(id, true, turnID, expectedVersion)
  const set = (value: ResultImageState) => {
    if (!signal.aborted) onState(value)
  }
  const retryOrFail = () => {
    if (signal.aborted) return
    if (retryCount < maxSupersededRetries) {
      void loadResultImage(params, retryCount + 1)
      return
    }
    set({ error: '图片不可用' })
  }
  const isOutcomeUriLive = (uri: string, offline?: boolean): boolean => {
    if (uri.startsWith('data:')) return true
    if (deps.readResultImage(scope, ref, cachedKey) === uri) return true
    if (offline && !thumbnail && deps.readResultImage(scope, ref, previewKey) === uri) return true
    return false
  }
  let watchingSlot = false
  let watchingPreviewSlot = false
  let unsubPreviewSlot: (() => void) | undefined
  let settled = false
  let hasPublishedUri = false
  let publishedFileUri: string | undefined
  let publishedOffline = false
  let publishedFromPreview = false
  let allowPreviewFallback = false
  const stopWatchingPreviewSlot = () => {
    if (!unsubPreviewSlot) return
    const unsub = unsubPreviewSlot
    unsubPreviewSlot = undefined
    watchingPreviewSlot = false
    unsub()
  }
  const publish = (value: ResultImageState, reqToken?: ResultImageRequestToken, previewFallbackEligible = false) => {
    const fromPreview = !thumbnail
      && Boolean(value.uri)
      && Boolean(value.offline)
      && (value.uri!.startsWith('data:')
        ? previewFallbackEligible
        : deps.readResultImage(scope, ref, cachedKey) !== value.uri && deps.readResultImage(scope, ref, previewKey) === value.uri)
    hasPublishedUri = Boolean(value.uri)
    publishedFileUri = value.uri && !value.uri.startsWith('data:') ? value.uri : undefined
    publishedOffline = Boolean(value.offline)
    publishedFromPreview = fromPreview
    allowPreviewFallback = !thumbnail && (fromPreview || previewFallbackEligible)
    settled = Boolean(value.uri || value.error)
    const { previewFallback: _ignored, ...rest } = value
    set(allowPreviewFallback ? { ...rest, previewFallback: true } : rest)
    if (allowPreviewFallback) {
      watchPreviewSlot(reqToken)
    } else {
      stopWatchingPreviewSlot()
    }
  }
  const watchPreviewSlot = (reqToken?: ResultImageRequestToken) => {
    if (thumbnail || watchingPreviewSlot || signal.aborted) return
    const onPreviewOutcome = (outcome: ResultImageSlotOutcome) => {
      if (signal.aborted) {
        stopWatchingPreviewSlot()
        return
      }
      if (!publishedFromPreview && !allowPreviewFallback) {
        stopWatchingPreviewSlot()
        return
      }
      if (outcome.evictedUri) {
        if (publishedFileUri === outcome.evictedUri) {
          hasPublishedUri = false
          publishedFileUri = undefined
          publishedOffline = false
          publishedFromPreview = false
          set(allowPreviewFallback ? { error: '暂时无法连接图片来源', previewFallback: true } : { error: '暂时无法连接图片来源' })
        }
        return
      }
      if (outcome.revoked) {
        allowPreviewFallback = false
        publish({ error: outcome.error || '图片不可用' })
        return
      }
      if (outcome.cleared) {
        if (publishedFromPreview) {
          hasPublishedUri = false
          publishedFileUri = undefined
          publishedOffline = false
          publishedFromPreview = false
          set(allowPreviewFallback ? { error: '暂时无法连接图片来源', previewFallback: true } : { error: '暂时无法连接图片来源' })
        }
        return
      }
      if (outcome.uri && (outcome.uri.startsWith('data:') || deps.readResultImage(scope, ref, previewKey) === outcome.uri)) {
        publish({ uri: outcome.uri, offline: true, error: '仅有缩略图，原图需要源机在线' }, reqToken, true)
        return
      }
      if (publishedFileUri && deps.readResultImage(scope, ref, previewKey) !== publishedFileUri) {
        publishedFromPreview = false
        hasPublishedUri = false
        publishedFileUri = undefined
        publishedOffline = false
        set(allowPreviewFallback ? { error: '暂时无法连接图片来源', previewFallback: true } : { error: '暂时无法连接图片来源' })
      }
    }
    if (deps.subscribeResultImageSlotKey) {
      watchingPreviewSlot = true
      unsubPreviewSlot = deps.subscribeResultImageSlotKey(scope, ref, previewKey, signal, onPreviewOutcome)
    } else if (reqToken) {
      watchingPreviewSlot = true
      unsubPreviewSlot = deps.subscribeResultImageSlot(reqToken, signal, onPreviewOutcome, previewKey)
    }
  }
  const watchSlot = (reqToken: ResultImageRequestToken) => {
    if (watchingSlot || signal.aborted) return
    watchingSlot = true
    let unsubscribe = () => {}
    unsubscribe = deps.subscribeResultImageSlot(reqToken, signal, outcome => {
      if (signal.aborted) {
        unsubscribe()
        return
      }
      if (outcome.evictedUri) {
        if (publishedFileUri === outcome.evictedUri) {
          hasPublishedUri = false
          publishedFileUri = undefined
          publishedOffline = false
          if (publishedFromPreview) {
            publishedFromPreview = false
            set(allowPreviewFallback ? { error: '暂时无法连接图片来源', previewFallback: true } : { error: '暂时无法连接图片来源' })
          } else {
            settled = false
            if (deps.hasActiveSlotRequest(reqToken)) {
              set({ loading: true })
            } else {
              publish({ error: '图片不可用' })
            }
          }
        }
        return
      }
      if (outcome.revoked) {
        if (!settled || hasPublishedUri) {
          publish({ error: outcome.error || '图片不可用' })
        }
        return
      }
      if (outcome.cleared) {
        if (hasPublishedUri) {
          hasPublishedUri = false
          publishedFileUri = undefined
          publishedOffline = false
          publishedFromPreview = false
          allowPreviewFallback = false
          settled = false
          stopWatchingPreviewSlot()
          if (deps.hasActiveSlotRequest(reqToken)) {
            set({ loading: true })
          } else {
            publish({ error: '图片不可用' })
          }
        }
        return
      }
      if (outcome.cancelled) {
        if (!settled) {
          watchingSlot = false
          unsubscribe()
          retryOrFail()
        }
        return
      }
      if (outcome.uri && isOutcomeUriLive(outcome.uri, outcome.offline)) {
        publish({ uri: outcome.uri, offline: outcome.offline, error: outcome.error }, reqToken, Boolean(outcome.previewFallback))
        return
      }
      if (!settled) {
        if (outcome.error) {
          publish({ error: outcome.error }, reqToken, Boolean(outcome.previewFallback))
        } else {
          watchingSlot = false
          unsubscribe()
          retryOrFail()
        }
      } else if (publishedFileUri && !isOutcomeUriLive(publishedFileUri, publishedOffline)) {
        publish({ error: outcome.error || '图片不可用' }, reqToken, Boolean(outcome.previewFallback))
      }
    })
  }
  const adoptOrSubscribe = (reqToken: ResultImageRequestToken, revokedHint: boolean) => {
    if (signal.aborted) return
    if (!deps.isResultImageTokenScopeCurrent(reqToken)) {
      if (!settled || hasPublishedUri) {
        publish({ error: '图片不可用' })
      }
      return
    }
    const existing = deps.getResultImageSlotOutcome(reqToken)
    if (existing) {
      if (existing.uri && isOutcomeUriLive(existing.uri, existing.offline)) {
        publish({ uri: existing.uri, offline: existing.offline, error: existing.error }, reqToken, Boolean(existing.previewFallback))
        watchSlot(reqToken)
        return
      }
      if (existing.error && !existing.uri) {
        publish({ error: existing.error }, reqToken, Boolean(existing.previewFallback))
        watchSlot(reqToken)
        return
      }
    }
    if (revokedHint) {
      publish({ error: '图片不可用' })
      watchSlot(reqToken)
      return
    }
    if (!deps.hasActiveSlotRequest(reqToken)) {
      retryOrFail()
      return
    }
    watchSlot(reqToken)
  }

  // Validate cached images after reconnect; while offline with a cached image
  // present, display it immediately while still subscribing to eviction,
  // revocation, replacement, preview-fallback, and session-purge notifications.
  if (!online && retryCount === 0 && deps.readResultImage(scope, ref, cachedKey)) {
    if (deps.subscribeResultImageSlotKey) {
      let receivedNotification = false
      deps.subscribeResultImageSlotKey(scope, ref, cachedKey, signal, outcome => {
        if (signal.aborted) return
        if (outcome.evictedUri) {
          if (publishedFileUri === outcome.evictedUri) {
            receivedNotification = true
            if (publishedFromPreview) {
              hasPublishedUri = false
              publishedFileUri = undefined
              publishedOffline = false
              publishedFromPreview = false
              set(allowPreviewFallback ? { error: '暂时无法连接图片来源', previewFallback: true } : { error: '暂时无法连接图片来源' })
            } else {
              publish({ error: '图片不可用' })
            }
          }
          return
        }
        if (outcome.revoked || outcome.cleared) {
          receivedNotification = true
          publish({ error: outcome.error || '图片不可用' })
          return
        }
        if (outcome.uri && isOutcomeUriLive(outcome.uri, outcome.offline)) {
          receivedNotification = true
          publish({ uri: outcome.uri, offline: outcome.offline ?? true, error: outcome.error }, undefined, Boolean(outcome.previewFallback))
          return
        }
        if (outcome.error && outcome.previewFallback && !thumbnail) {
          receivedNotification = true
          publish({ error: outcome.error }, undefined, true)
        }
      })
      await Promise.resolve()
      if (signal.aborted || receivedNotification) return
      const latest = deps.readResultImage(scope, ref, cachedKey)
      if (latest) publish({ uri: latest, offline: true })
      else publish({ error: '图片不可用' })
      return
    }
  }

  const reqToken = deps.beginResultImageRequest(scope, ref, id, thumbnail, turnID, expectedVersion)
  const onAbort = () => deps.finishResultImageRequest(reqToken, true)
  signal.addEventListener('abort', onAbort, { once: true })
  let liveRetainedUri = deps.readResultImage(scope, ref, cachedKey)
  const retainedPreviewUri = thumbnail ? undefined : deps.readResultImage(scope, ref, previewKey)
  const retainedPreviewFileUri = retainedPreviewUri && !retainedPreviewUri.startsWith('data:') ? retainedPreviewUri : undefined
  const showingPreviewFallback = !thumbnail && !liveRetainedUri && Boolean(
    retainedPreviewFallback ?? deps.wasResultImagePreviewFallback?.(scope, ref, cachedKey),
  )
  let allowInFlightPreviewRestore = showingPreviewFallback
  let activeRetainedPreviewUri = showingPreviewFallback ? retainedPreviewUri : retainedPreviewFileUri
  let inFlightCleared = false
  let unsubInFlight: (() => void) | undefined
  let unsubInFlightPreview: (() => void) | undefined
  const stopInFlightWatch = () => {
    if (unsubInFlight) {
      const fn = unsubInFlight
      unsubInFlight = undefined
      fn()
    }
    if (unsubInFlightPreview) {
      const fn = unsubInFlightPreview
      unsubInFlightPreview = undefined
      fn()
    }
  }
  const onInFlightOutcome = (outcome: ResultImageSlotOutcome, isPreview: boolean) => {
    if (signal.aborted) {
      stopInFlightWatch()
      return
    }
    if (outcome.revoked) {
      stopInFlightWatch()
      publish({ error: outcome.error || '图片不可用' })
      return
    }
    if (outcome.cleared && (!isPreview || !liveRetainedUri) && !inFlightCleared) {
      inFlightCleared = true
      liveRetainedUri = undefined
      activeRetainedPreviewUri = undefined
      allowInFlightPreviewRestore = false
      set({ loading: true })
      return
    }
    if (outcome.evictedUri && (outcome.evictedUri === liveRetainedUri || (!liveRetainedUri && outcome.evictedUri === activeRetainedPreviewUri)) && !inFlightCleared) {
      inFlightCleared = true
      if (outcome.evictedUri === liveRetainedUri) liveRetainedUri = undefined
      if (outcome.evictedUri === activeRetainedPreviewUri) activeRetainedPreviewUri = undefined
      set(allowInFlightPreviewRestore ? { loading: true, previewFallback: true } : { loading: true })
      return
    }
    if (!isPreview && outcome.uri && liveRetainedUri && outcome.uri !== liveRetainedUri && !inFlightCleared) {
      if (!deps.isResultImageRequestValid(reqToken).valid) {
        inFlightCleared = true
        liveRetainedUri = undefined
        set({ loading: true })
      }
    } else if (isPreview && !liveRetainedUri && outcome.uri) {
      if (allowInFlightPreviewRestore && outcome.uri !== activeRetainedPreviewUri && (outcome.uri.startsWith('data:') || deps.readResultImage(scope, ref, previewKey) === outcome.uri)) {
        activeRetainedPreviewUri = outcome.uri
        inFlightCleared = false
        set({ uri: outcome.uri, offline: true, error: '仅有缩略图，原图需要源机在线', previewFallback: true })
      } else if (activeRetainedPreviewUri && outcome.uri !== activeRetainedPreviewUri && !inFlightCleared) {
        inFlightCleared = true
        activeRetainedPreviewUri = undefined
        set({ loading: true })
      }
    }
  }
  unsubInFlight = deps.subscribeResultImageSlot(reqToken, signal, outcome => onInFlightOutcome(outcome, false))
  if (!thumbnail && !liveRetainedUri && (activeRetainedPreviewUri || allowInFlightPreviewRestore)) {
    unsubInFlightPreview = deps.subscribeResultImageSlot(reqToken, signal, outcome => onInFlightOutcome(outcome, true), previewKey)
  }
  if (showingPreviewFallback && retainedPreviewUri) {
    set({ uri: retainedPreviewUri, offline: true, error: '仅有缩略图，原图需要源机在线', previewFallback: true })
  }
  try {
    let content = await deps.fetchAttachment(gateway, token, session, id, thumbnail, signal, turnID)
    if (signal.aborted) return
    const checkBeforeSave = deps.isResultImageRequestValid(reqToken)
    if (!checkBeforeSave.valid) {
      stopInFlightWatch()
      adoptOrSubscribe(reqToken, checkBeforeSave.revoked)
      return
    }
    if (!content || !imageExtension(content.mime) || !content.data) {
      throw new Error('图片数据不可读取')
    }
    if (expectedVersion) {
      const responseVersion = content.version?.trim() || ''
      const expectedHex = isSha256Hex(expectedVersion) ? expectedVersion.toLowerCase() : undefined
      if (responseVersion) {
        const matchesVersion = expectedHex
          ? responseVersion.toLowerCase() === expectedHex
          : responseVersion === expectedVersion
        if (!matchesVersion) {
          throw new Error('图片版本已更新，请重新查看')
        }
        if (!thumbnail && expectedHex && sha256Base64(content.data) !== expectedHex) {
          throw new Error('图片版本已更新，请重新查看')
        }
      } else if (expectedHex) {
        const actualDigest = sha256Base64(content.data)
        if (actualDigest !== expectedHex) {
          if (!thumbnail) {
            throw new Error('图片版本已更新，请重新查看')
          }
          // Old gateway omitted content.version on a resized thumbnail; fetch
          // the full image, verify its SHA-256 digest, and store the verified
          // full bytes rather than the unverified first thumbnail response.
          const full = await deps.fetchAttachment(gateway, token, session, id, false, signal, turnID)
          if (signal.aborted) return
          const checkAfterFull = deps.isResultImageRequestValid(reqToken)
          if (!checkAfterFull.valid) {
            stopInFlightWatch()
            adoptOrSubscribe(reqToken, checkAfterFull.revoked)
            return
          }
          const fullVer = full?.version?.trim() || ''
          if (!full || !imageExtension(full.mime) || !full.data || (fullVer && fullVer.toLowerCase() !== expectedHex) || sha256Base64(full.data) !== expectedHex) {
            throw new Error('图片版本已更新，请重新查看')
          }
          content = full
        }
      }
    }
    const outcome = await deps.saveResultImageWithToken(scope, ref, cachedKey, content, signal, reqToken)
    stopInFlightWatch()
    if (signal.aborted) return
    if (outcome.status === 'saved') {
      // Re-verify generation and live disk presence after awaiting save so a
      // revocation, replacement, or cache eviction that landed in the microtask
      // gap never publishes a deleted URI.
      const checkAfterCommit = deps.isResultImageRequestValid(reqToken)
      if (!checkAfterCommit.valid) {
        adoptOrSubscribe(reqToken, checkAfterCommit.revoked)
        return
      }
      if (!isOutcomeUriLive(outcome.uri, false)) {
        publish({ error: '图片不可用' })
        watchSlot(reqToken)
        return
      }
      publish({ uri: outcome.uri })
      watchSlot(reqToken)
      return
    }
    if (outcome.status === 'invalidated') {
      adoptOrSubscribe(reqToken, outcome.revoked)
      return
    }
    // Only use a Data URI fallback when the request itself is still valid and
    // disk persistence is unavailable (for example web preview or full cache).
    const checkAfterSave = deps.isResultImageRequestValid(reqToken)
    if (!checkAfterSave.valid) {
      adoptOrSubscribe(reqToken, checkAfterSave.revoked)
      return
    }
    const dataUri = `data:${content.mime};base64,${content.data}`
    deps.recordResultImageSuccess(reqToken, dataUri)
    publish({ uri: dataUri })
    watchSlot(reqToken)
  } catch (error) {
    stopInFlightWatch()
    if (signal.aborted) return
    const check = deps.isResultImageRequestValid(reqToken)
    if (error instanceof ApiError) {
      if ([401, 403].includes(error.status)) {
        const msg = errorMessage(error)
        if (deps.isResultImageTokenScopeCurrent(reqToken)) {
          deps.recordResultImageSlotOutcome(reqToken, { error: msg })
          deps.purgeResults(scope, ref)
        }
        publish({ error: msg })
        return
      }
      if ([404, 410].includes(error.status)) {
        const msg = errorMessage(error)
        const res = deps.revokeResultImage(reqToken, msg)
        if (res.accepted) {
          publish({ error: msg })
          watchSlot(reqToken)
        } else if (res.sameSlotSuperseded) {
          adoptOrSubscribe(reqToken, check.revoked)
        } else {
          // Rejected only because a newer request on the sibling variant (e.g.
          // full image) already succeeded; keep the sibling cache intact while
          // settling this variant's own view cleanly instead of hanging.
          deps.recordResultImageSlotOutcome(reqToken, { error: msg })
          publish({ error: msg })
          watchSlot(reqToken)
        }
        return
      }
      if ([0, 502, 503, 504].includes(error.status)) {
        if (!check.valid) {
          adoptOrSubscribe(reqToken, check.revoked)
          return
        }
        // Re-read the live cache at error time so a delayed 503 never returns
        // a stale URI that was replaced or deleted while this request ran.
        const latestCached = deps.readResultImage(scope, ref, cachedKey)
        const latestPreview = thumbnail ? undefined : deps.readResultImage(scope, ref, previewKey)
        const uri = latestCached || latestPreview
        const previewFallback = !thumbnail && !latestCached
        const offlineState: ResultImageSlotOutcome = {
          uri,
          offline: !!uri,
          error: latestCached ? undefined : latestPreview ? '仅有缩略图，原图需要源机在线' : '暂时无法连接图片来源',
          previewFallback,
        }
        deps.recordResultImageSlotOutcome(reqToken, offlineState)
        publish(offlineState, reqToken, previewFallback)
        watchSlot(reqToken)
        return
      }
    }
    if (!check.valid) {
      adoptOrSubscribe(reqToken, check.revoked)
      return
    }
    const msg = errorMessage(error)
    deps.recordResultImageSlotOutcome(reqToken, { error: msg })
    publish({ error: msg })
    watchSlot(reqToken)
  } finally {
    stopInFlightWatch()
    signal.removeEventListener('abort', onAbort)
    deps.finishResultImageRequest(reqToken, signal.aborted)
  }
}
