export type AssetStatus = 'ready' | 'missing' | 'unavailable' | 'pending'

export type MessagePart =
  | { type: 'text'; text?: string }
  | { type: 'image'; attachment_id?: string; status?: AssetStatus; version?: string }

export interface ResultAsset {
  id: string
  name: string
  mime?: string
  version?: string
  status: AssetStatus
  size?: number
}

export interface ResultContent {
  name: string
  mime: string
  version?: string
  data: string
}

export interface ReviewSummary {
  version?: string
  status: 'ready' | 'pending' | 'unavailable' | 'expired' | 'failed' | 'empty'
  scope?: 'turn' | 'workspace'
  reason?: string
  file_count?: number
  added?: number
  deleted?: number
  partial?: boolean
}

export interface ReviewFile {
  id: string
  path: string
  old_path?: string
  status: string
  added?: number
  deleted?: number
  binary?: boolean
}

export interface ReviewPatch {
  file_id: string
  text: string
  truncated?: boolean
}

// The same relative path can have different bytes in every turn. A preview
// must accompany the selected patch, never a matching filename alone.
export function reviewImageUri(result: TurnResult, version: string, id: string): string | undefined {
  const { review, content } = result
  if (!content || review.summary.status !== 'ready' || review.summary.version !== version ||
    review.patch?.file_id !== id || review.patch.truncated) return undefined
  const { data, mime } = content
  if (!data || !imageExtension(mime) || base64Size(data) > 4 * 1024 * 1024) return undefined
  try {
    if (imageMime(data) !== mime) return undefined
  } catch {
    return undefined
  }
  return `data:${mime};base64,${data}`
}

export interface TurnResult {
  review: {
    summary: ReviewSummary
    files?: ReviewFile[]
    patch?: ReviewPatch
    has_more?: boolean
    next_offset?: number
  }
  images?: ResultAsset[]
  artifacts?: ResultAsset[]
  content?: ResultContent
}

// Only offer an entry when at least one result can be opened.
export function displayableResults(result?: TurnResult) {
  const summary = result?.review.summary
  return {
    files: summary?.status === 'ready' && summary.version ? summary.file_count ?? 0 : 0,
    images: result?.images?.filter(asset => asset.status === 'ready') ?? [],
    artifacts: result?.artifacts?.filter(asset => asset.status === 'ready') ?? [],
  }
}

// A turn can advertise its entry before any result is ready, so the panel
// does not pop in only after preparation finishes.
export function resultPending(result?: TurnResult): boolean {
  if (result?.review.summary.status === 'pending') return true
  return [...(result?.images ?? []), ...(result?.artifacts ?? [])].some(asset => asset.status === 'pending')
}

export interface TurnResultUpdate {
  turn_id: string
  result: TurnResult
}

export interface ResultQuery {
  review?: { version?: string; list?: boolean; file_id?: string; offset?: number; limit?: number }
  asset_id?: string
  thumbnail?: boolean
}

export const maxDraftImages = 8
export const maxDraftImageBytes = 8 * 1024 * 1024

const imageTypes: Record<string, string> = {
  'image/png': 'png',
  'image/jpeg': 'jpg',
  'image/gif': 'gif',
  'image/webp': 'webp',
  'image/bmp': 'bmp',
}

export function imageExtension(mime: string): string | undefined {
  return imageTypes[mime]
}

export function imageMime(data: string): string | undefined {
  if (data.startsWith('iVBORw0KGgo')) return 'image/png'
  if (data.startsWith('/9j/')) return 'image/jpeg'
  if (data.startsWith('R0lGOD')) return 'image/gif'
  if (data.startsWith('Qk')) return 'image/bmp'
  if (data.length >= 16 && data.startsWith('UklGR') && atob(data.slice(0, 16)).slice(8) === 'WEBP') return 'image/webp'
  return undefined
}

export function base64Size(data: string): number {
  return Math.floor(data.length * 3 / 4) - (data.endsWith('==') ? 2 : data.endsWith('=') ? 1 : 0)
}

export function fileName(name: string): string {
  const leaf = name.split(/[\\/]/).pop() ?? ''
  const clean = leaf.replace(/[^\p{L}\p{N}.() _-]/gu, '_').trim()
  return clean && clean !== '.' && clean !== '..' ? clean.slice(-120) : '附件'
}

export function reviewStatus(summary: ReviewSummary): string {
  switch (summary.status) {
    case 'ready':
      return `${summary.file_count ?? 0} 个文件`
    case 'empty':
      return '无改动'
    case 'pending':
      return '改动正在准备'
    case 'expired':
      return '改动已过期'
    case 'failed':
      return '改动记录失败'
    case 'unavailable':
      return summary.reason === 'no_baseline' ? '历史轮次缺少 Git 快照' : '改动暂不可用'
  }
}

export function assetKind(asset: Pick<ResultAsset, 'name' | 'mime'>): string {
  const mime = (asset.mime ?? '').split(';')[0].trim().toLowerCase()
  if (mime.startsWith('image/')) return '图片'
  if (mime === 'text/html') return 'HTML'
  if (mime === 'text/markdown') return 'Markdown'
  if (mime === 'application/json') return 'JSON'
  if (mime.startsWith('text/')) return '文本'
  const ext = asset.name.split('.').pop()?.toLowerCase() ?? ''
  return ext && ext !== asset.name.toLowerCase() ? ext.toUpperCase() : '文件'
}

export function assetStatus(status?: AssetStatus): string {
  switch (status) {
    case 'ready': return '可查看'
    case 'missing': return '图片暂未同步'
    case 'unavailable': return '暂不可用'
    default: return '正在准备'
  }
}

// Backfill can publish a versioned turn result before the transcript is
// refreshed. Only restore the same occurrence within its own turn.
export function resolveMessageImages(parts: MessagePart[], result?: TurnResult): MessagePart[] {
  if (!result?.images?.length) return parts
  return parts.map(part => {
    if (part.type !== 'image' || !part.attachment_id || (part.status !== 'missing' && part.status !== 'pending')) return part
    const image = result.images?.find(asset => asset.id === part.attachment_id)
    if (image?.status !== 'ready' || !image.version || (part.version && part.version !== image.version)) return part
    return { ...part, status: 'ready', version: image.version }
  })
}

export function matchesImagePrompt(parts: MessagePart[] | undefined, text: string, imageCount: number): boolean {
  if (!parts?.length || parts.filter(part => part.type === 'image').length !== imageCount) return false
  // The source parser may split or pad text around image placeholders.
  const prompt = parts.filter(part => part.type === 'text').map(part => part.text ?? '').join('').trim()
  return prompt === text || (!text && prompt === '请查看附带的图片。')
}

export function validTurnID(turnID?: string): string | undefined {
  return turnID && /^[A-Za-z0-9_-]{16,80}$/.test(turnID) ? turnID : undefined
}

export function resultImageCacheKey(id: string, thumbnail: boolean, turnID?: string, version?: string): string {
  const validTurn = validTurnID(turnID)
  const ver = version?.trim() || ''
  if (ver) return JSON.stringify([id, thumbnail, validTurn ?? '', ver])
  return validTurn ? JSON.stringify([id, thumbnail, validTurn]) : JSON.stringify([id, thumbnail])
}

export function resultImageItemIdentity(id: string, turnID?: string): string {
  const validTurn = validTurnID(turnID)
  return validTurn ? JSON.stringify([id, validTurn]) : JSON.stringify([id])
}

export function parseResultImageCacheKey(key: string): { id: string; thumbnail: boolean; turnID?: string; version?: string } | undefined {
  try {
    const parsed = JSON.parse(key)
    if (!Array.isArray(parsed) || parsed.length < 2 || typeof parsed[0] !== 'string' || typeof parsed[1] !== 'boolean') {
      return undefined
    }
    const turnID = typeof parsed[2] === 'string' ? validTurnID(parsed[2]) : undefined
    const version = typeof parsed[3] === 'string' && parsed[3].trim() ? parsed[3].trim() : undefined
    return { id: parsed[0], thumbnail: parsed[1], turnID, version }
  } catch {
    return undefined
  }
}

export function isSha256Hex(value?: string): boolean {
  return Boolean(value && /^[0-9a-f]{64}$/i.test(value.trim()))
}

const sha256K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
])

function decodeBase64Bytes(input: string): Uint8Array | undefined {
  const clean = input.replace(/\s+/g, '')
  if (clean.length === 0) return new Uint8Array(0)
  if (clean.length % 4 !== 0) return undefined
  const pad = clean.endsWith('==') ? 2 : clean.endsWith('=') ? 1 : 0
  const out = new Uint8Array((clean.length / 4) * 3 - pad)
  let o = 0
  const val = (code: number): number => {
    if (code >= 65 && code <= 90) return code - 65
    if (code >= 97 && code <= 122) return code - 71
    if (code >= 48 && code <= 57) return code + 4
    if (code === 43) return 62
    if (code === 47) return 63
    return -1
  }
  for (let i = 0; i < clean.length; i += 4) {
    const a = val(clean.charCodeAt(i))
    const b = val(clean.charCodeAt(i + 1))
    const cEq = clean.charCodeAt(i + 2) === 61
    const dEq = clean.charCodeAt(i + 3) === 61
    const c = cEq ? 0 : val(clean.charCodeAt(i + 2))
    const d = dEq ? 0 : val(clean.charCodeAt(i + 3))
    if (a < 0 || b < 0 || c < 0 || d < 0) return undefined
    const n = (a << 18) | (b << 12) | (c << 6) | d
    out[o++] = (n >>> 16) & 0xff
    if (!cEq) out[o++] = (n >>> 8) & 0xff
    if (!dEq) out[o++] = n & 0xff
  }
  return out
}

// Synchronous FIPS 180-4 SHA-256 over base64-encoded bytes (works in Hermes,
// Web, and Node without async WebCrypto dependencies).
export function sha256Base64(data: string): string | undefined {
  const bytes = decodeBase64Bytes(data)
  if (!bytes) return undefined
  const bitLenHi = Math.floor((bytes.length * 8) / 0x100000000) >>> 0
  const bitLenLo = (bytes.length * 8) >>> 0
  const paddedLen = Math.ceil((bytes.length + 9) / 64) * 64
  const buf = new Uint8Array(paddedLen)
  buf.set(bytes)
  buf[bytes.length] = 0x80
  const view = new DataView(buf.buffer)
  view.setUint32(paddedLen - 8, bitLenHi, false)
  view.setUint32(paddedLen - 4, bitLenLo, false)
  let h0 = 0x6a09e667, h1 = 0xbb67ae85, h2 = 0x3c6ef372, h3 = 0xa54ff53a
  let h4 = 0x510e527f, h5 = 0x9b05688c, h6 = 0x1f83d9ab, h7 = 0x5be0cd19
  const w = new Uint32Array(64)
  for (let off = 0; off < paddedLen; off += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(off + i * 4, false)
    for (let i = 16; i < 64; i++) {
      const s0 = ((w[i - 15] >>> 7) | (w[i - 15] << 25)) ^ ((w[i - 15] >>> 18) | (w[i - 15] << 14)) ^ (w[i - 15] >>> 3)
      const s1 = ((w[i - 2] >>> 17) | (w[i - 2] << 15)) ^ ((w[i - 2] >>> 19) | (w[i - 2] << 13)) ^ (w[i - 2] >>> 10)
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0
    }
    let a = h0, b = h1, c = h2, d = h3, e = h4, f = h5, g = h6, h = h7
    for (let i = 0; i < 64; i++) {
      const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7))
      const ch = (e & f) ^ (~e & g)
      const temp1 = (h + S1 + ch + sha256K[i] + w[i]) >>> 0
      const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10))
      const maj = (a & b) ^ (a & c) ^ (b & c)
      const temp2 = (S0 + maj) >>> 0
      h = g; g = f; f = e; e = (d + temp1) >>> 0
      d = c; c = b; b = a; a = (temp1 + temp2) >>> 0
    }
    h0 = (h0 + a) >>> 0; h1 = (h1 + b) >>> 0; h2 = (h2 + c) >>> 0; h3 = (h3 + d) >>> 0
    h4 = (h4 + e) >>> 0; h5 = (h5 + f) >>> 0; h6 = (h6 + g) >>> 0; h7 = (h7 + h) >>> 0
  }
  const hex = (n: number) => (n >>> 0).toString(16).padStart(8, '0')
  return hex(h0) + hex(h1) + hex(h2) + hex(h3) + hex(h4) + hex(h5) + hex(h6) + hex(h7)
}

export interface GalleryPicture {
  id: string
  name?: string
  version?: string
  turnID?: string
}

// Keeps the open lightbox picture aligned with the latest gallery metadata when
// an attachment updates its version in place (for example v1 -> v2), preserving
// gallery position and triggering a reload of the updated version.
export function resolveGalleryTarget<T extends GalleryPicture>(target: T, gallery?: T[]): {
  target: T
  items: T[]
  index: number
} {
  if (!gallery || gallery.length === 0) {
    return { target, items: [target], index: 0 }
  }
  const sameTurn = (item: T) => (item.turnID ?? '') === (target.turnID ?? '')
  const exact = gallery.findIndex(item => item.id === target.id && sameTurn(item) && item.version === target.version)
  const matched = exact >= 0
    ? exact
    : gallery.findIndex(item => item.id === target.id && sameTurn(item))
  const fallback = matched >= 0 ? matched : gallery.findIndex(item => item.id === target.id)
  if (fallback < 0) {
    return { target, items: [target], index: 0 }
  }
  const resolved = gallery[fallback]
  const items = gallery.length > 1 ? gallery : [resolved]
  return { target: resolved, items, index: items.length > 1 ? fallback : 0 }
}

// 128-bit deterministic content fingerprint over mime + base64 payload + length
// so cached filenames change whenever the server replaces an attachment's bytes.
export function resultImageContentTag(mime: string, data: string): string {
  let h1 = 0x811c9dc5 | 0
  let h2 = 0x9e3779b1 | 0
  let h3 = 0x85ebca6b | 0
  let h4 = 0xc2b2ae35 | 0
  const mix = (code: number) => {
    h1 = Math.imul(h1 ^ code, 0x01000193)
    h2 = Math.imul(h2 ^ ((code << 3) | (code >>> 29)), 0x85ebca77)
    h3 = Math.imul(h3 ^ (code + 0x9e37), 0xc2b2ae3d)
    h4 = Math.imul(h4 ^ ((code * 31) ^ (h1 >>> 16)), 0x27d4eb2f)
  }
  for (let i = 0; i < mime.length; i++) mix(mime.charCodeAt(i))
  mix(0)
  for (let i = 0; i < data.length; i++) mix(data.charCodeAt(i))
  mix(data.length)
  mix(data.length >>> 16)
  const hex = (n: number) => (n >>> 0).toString(16).padStart(8, '0')
  return hex(h1) + hex(h2) + hex(h3) + hex(h4)
}
