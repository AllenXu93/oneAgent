// The browser preview uses a data URL over the active session instead of a
// persistent browser store. No bearer token is put in an image URL.
import { fileName, type ResultContent } from './results'

export function activateResultFiles(_scope: string) {}
export function clearResultFiles(_scope: string, _session?: string) {}
export function readResultImage(_scope: string, _session: string, _key: string): string | undefined { return undefined }
export function deleteResultImage(_scope: string, _session: string, _key: string) {}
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
