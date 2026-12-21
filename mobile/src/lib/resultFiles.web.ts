// The browser preview uses a data URL over the active session instead of a
// persistent browser store. No bearer token is put in an image URL.
import { fileName, type ResultContent } from './results'
import {
  activateResultImageScope,
  beginResultImageRequest,
  clearResultImageScope,
  finishResultImageRequest,
  getAuthorizedScope,
  getResultImageSlotOutcome,
  hasActiveSlotRequest,
  isResultImageRequestValid,
  isResultImageTokenScopeCurrent,
  markSlotDeleted,
  readMountedResultImageDataUri,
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

export function activateResultFiles(scope: string) {
  activateResultImageScope(scope)
}

export function clearResultFiles(scope: string, session?: string) {
  clearResultImageScope(scope, session)
}

export function readResultImage(scope: string, session: string, key: string): string | undefined {
  return readMountedResultImageDataUri(scope, session, key)
}

export function deleteResultImage(scope: string, session: string, key: string) {
  if (!scope || scope !== getAuthorizedScope()) return
  markSlotDeleted(scope, session, key)
}

export function revokeResultImage(token: ResultImageRequestToken, error: string): { accepted: boolean; sameSlotSuperseded: boolean } {
  const decision = tryRevokeResultImage(token, error)
  return { accepted: decision.accepted, sameSlotSuperseded: decision.sameSlotSuperseded }
}

export async function saveResultImageWithToken(
  _scope: string,
  _session: string,
  _key: string,
  _content: ResultContent,
  signal: AbortSignal,
  token?: ResultImageRequestToken,
): Promise<SaveResultImageOutcome> {
  if (signal.aborted) {
    const check = token ? isResultImageRequestValid(token) : { valid: false, revoked: false }
    return { status: 'invalidated', revoked: check.revoked }
  }
  if (token) {
    const check = isResultImageRequestValid(token)
    if (!check.valid) return { status: 'invalidated', revoked: check.revoked }
  }
  return { status: 'fallback' }
}

export async function saveResultImage(_scope: string, _session: string, _key: string, _content: ResultContent, _signal: AbortSignal): Promise<string | undefined> { return undefined }

export async function exportResultFile(_scope: string, content: ResultContent, signal: AbortSignal) {
  if (signal.aborted) return
  const data = Uint8Array.from(atob(content.data), char => char.charCodeAt(0))
  const url = URL.createObjectURL(new Blob([data], { type: 'application/octet-stream' }))
  try {
    const link = document.createElement('a')
    link.href = url
    link.download = fileName(content.name)
    link.click()
  } finally {
    setTimeout(() => URL.revokeObjectURL(url), 1000)
  }
}
