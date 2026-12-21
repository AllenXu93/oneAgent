export const MIN_ZOOM_SCALE = 1
export const MAX_ZOOM_SCALE = 8
export const ZOOM_STEPS = [1, 1.5, 2, 3, 4, 6, 8] as const
export const MAX_NATIVE_DECODE_PIXELS = 16 * 1024 * 1024
export const MAX_NATIVE_DECODE_EDGE = 8192
export const FRESCO_RESIZE_MAX_EDGE = 2048
const MAX_JPEG_HEADER_SCAN_BYTES = 16 * 1024 * 1024

export type ImageFormat = 'png' | 'jpeg' | 'gif' | 'webp' | 'bmp'

export interface DataUriImageInfo extends Size {
  format: ImageFormat
  animated: boolean
}

export interface ImageZoomState {
  scale: number
  tx: number
  ty: number
  rotation: number // 0, 90, 180, 270 clockwise
}

export interface Size {
  width: number
  height: number
}

export interface Point {
  x: number
  y: number
}

export interface Rect {
  x: number
  y: number
  width: number
  height: number
}

export function initialZoomState(): ImageZoomState {
  return { scale: 1, tx: 0, ty: 0, rotation: 0 }
}

export function rotatedSize(natural: Size, rotation: number): Size {
  const norm = ((rotation % 360) + 360) % 360
  if (norm === 90 || norm === 270) {
    return { width: natural.height, height: natural.width }
  }
  return { width: natural.width, height: natural.height }
}

/**
 * Computes the fitted image box inside a viewport container (matching
 * `resizeMode="contain"`), accounting for 90-degree rotations.
 */
export function fittedBox(viewport: Size, natural: Size, rotation = 0): Size {
  if (viewport.width <= 0 || viewport.height <= 0) {
    return { width: 0, height: 0 }
  }
  const rot = rotatedSize(natural, rotation)
  if (rot.width <= 0 || rot.height <= 0) {
    return { width: viewport.width, height: viewport.height }
  }
  const scale = Math.min(viewport.width / rot.width, viewport.height / rot.height)
  return {
    width: rot.width * scale,
    height: rot.height * scale,
  }
}

export function nativeRenderScale(scale: number, fitted: Size, original: Size | undefined, pixelRatio: number): number {
  if (!(scale > 0 && fitted.width > 0 && fitted.height > 0 && pixelRatio > 0)) {
    return 1
  }
  if (scale <= MIN_ZOOM_SCALE + 0.001) {
    return 1
  }
  const tier = 2 ** Math.ceil(Math.log2(scale))
  const sourceScale = original && original.width > 0 && original.height > 0
    ? Math.min(original.width / fitted.width, original.height / fitted.height) / pixelRatio
    : tier
  const budgetScale = Math.sqrt(MAX_NATIVE_DECODE_PIXELS / (fitted.width * fitted.height)) / pixelRatio
  const edgeScale = MAX_NATIVE_DECODE_EDGE / (Math.max(fitted.width, fitted.height) * pixelRatio)
  return Math.max(1, Math.min(tier, sourceScale, budgetScale, edgeScale))
}

/**
 * Keeps the current decode tier while a gesture is active, including at Fit.
 */
export function nextDecodePeakScale(previousPeak: number, nextScale: number, gestureActive = false): number {
  if (!(nextScale > MIN_ZOOM_SCALE + 0.001)) {
    return gestureActive ? previousPeak : MIN_ZOOM_SCALE
  }
  return Math.max(MIN_ZOOM_SCALE, previousPeak, nextScale)
}

export function exceedsNativeDecodeBudget(size: Size | undefined): boolean {
  if (!(size && size.width > 0 && size.height > 0)) return false
  return size.width * size.height > MAX_NATIVE_DECODE_PIXELS
    || Math.max(size.width, size.height) > MAX_NATIVE_DECODE_EDGE
}

/**
 * Identifies URIs that may be decoded by Android Fresco's animated decoders
 * (GIF or WebP). Verified static cache entries use `.static.webp`; legacy
 * `.webp` cache files and user-picked `.webp` files are probed for dimensions
 * first so oversized animated WebPs cannot bypass the decode budget offline.
 */
export function isAnimatedImageUri(uri: string, fileName?: string): boolean {
  if (/^data:image\/(?:gif|webp)(?:[;,]|$)/i.test(uri)) return true
  if (/\.(?:png|jpe?g|bmp|static\.webp)(?:$|[?#])/i.test(uri)) return false
  if (/\.(?:gif|webp)(?:$|[?#])/i.test(uri)) return true
  if (fileName) {
    const trimmed = fileName.trim()
    if (/\.static\.webp$/i.test(trimmed)) return false
    if (/\.(?:gif|webp)$/i.test(trimmed)) return true
  }
  return false
}

/**
 * Decides whether Android should bypass Fresco's ResizeOptions downsampling
 * (`resizeMethod="none"`). Fresco's 2-arg ResizeOptions caps bitmaps at 2048px
 * even when the requested dimensions exceed 2048px, so safe images within our
 * decode budget need full decode once zoomed in or when displayed near 1:1.
 */
export function androidFullDecode(
  decodePeak: number,
  fitted: Size,
  original: Size | undefined,
  pixelRatio: number,
  renderScale: number,
): boolean {
  if (!(original && original.width > 0 && original.height > 0 && fitted.width > 0 && fitted.height > 0 && pixelRatio > 0)) {
    return false
  }
  if (exceedsNativeDecodeBudget(original)) {
    return false
  }
  const maxOriginalEdge = Math.max(original.width, original.height)
  const fittedWidthPx = fitted.width * pixelRatio
  const requestedWidthPx = renderScale * fittedWidthPx
  if (decodePeak > MIN_ZOOM_SCALE + 0.001) {
    return requestedWidthPx >= original.width / 2
  }
  return maxOriginalEdge > FRESCO_RESIZE_MAX_EDGE && fittedWidthPx >= original.width * 0.75
}

const DATA_URI_BASE64_PREFIX = /^data:image\/[^;,]+(?:;[^;,]*)*;base64,/i

class Base64ByteReader {
  private readonly payload: string
  private readonly maxTotalBytes: number
  private charPos = 0
  private pending = ''
  private buf = new Uint8Array(0)
  private bufPos = 0
  private totalRead = 0
  private eof = false

  constructor(payload: string, maxTotalBytes: number) {
    this.payload = payload
    this.maxTotalBytes = maxTotalBytes
  }

  private fill(minBytes: number): boolean {
    if (typeof atob !== 'function') return false
    while (this.buf.length - this.bufPos < minBytes) {
      if (this.eof || this.totalRead >= this.maxTotalBytes) return false
      const remainingBudget = Math.max(1, this.maxTotalBytes - this.totalRead)
      const needed = minBytes - (this.buf.length - this.bufPos)
      const wantBytes = Math.min(remainingBudget, Math.max(12288, needed))
      const wantChars = Math.ceil(wantBytes / 3) * 4
      let acc = this.pending
      const end = this.payload.length
      if (acc.length < wantChars && this.charPos < end) {
        const need = wantChars - acc.length
        const raw = this.payload.slice(this.charPos, this.charPos + need)
        if (!/\s/.test(raw)) {
          acc += raw
          this.charPos += raw.length
        } else {
          let i = this.charPos
          for (; i < end && acc.length < wantChars; i++) {
            const code = this.payload.charCodeAt(i)
            if (code !== 32 && code !== 10 && code !== 13 && code !== 9) {
              acc += this.payload[i]
            }
          }
          this.charPos = i
        }
      }
      const reachedEnd = this.charPos >= end
      const rem = acc.length % 4
      if (!reachedEnd && rem !== 0) {
        this.pending = acc.slice(acc.length - rem)
        acc = acc.slice(0, acc.length - rem)
      } else {
        this.pending = ''
        if (rem === 1) {
          this.eof = true
          return false
        }
        if (rem > 1) {
          acc += '='.repeat(4 - rem)
        }
      }
      if (acc.length === 0) {
        this.eof = true
        return false
      }
      let bin: string
      try {
        bin = atob(acc)
      } catch {
        this.eof = true
        return false
      }
      const remaining = this.buf.length - this.bufPos
      const next = new Uint8Array(remaining + bin.length)
      if (remaining > 0) {
        next.set(this.buf.subarray(this.bufPos), 0)
      }
      for (let i = 0; i < bin.length; i++) {
        next[remaining + i] = bin.charCodeAt(i)
      }
      this.buf = next
      this.bufPos = 0
      this.totalRead += bin.length
      if (reachedEnd || acc.endsWith('=')) {
        this.eof = true
      }
    }
    return true
  }

  readByte(): number | undefined {
    if (!this.fill(1)) return undefined
    return this.buf[this.bufPos++]
  }

  readBytes(n: number): Uint8Array | undefined {
    if (n < 0) return undefined
    if (n === 0) return new Uint8Array(0)
    if (!this.fill(n)) return undefined
    const slice = this.buf.subarray(this.bufPos, this.bufPos + n)
    this.bufPos += n
    return slice
  }

  readUpTo(maxBytes: number): Uint8Array {
    if (maxBytes <= 0) return new Uint8Array(0)
    this.fill(maxBytes)
    const count = Math.min(maxBytes, this.buf.length - this.bufPos)
    const slice = this.buf.subarray(this.bufPos, this.bufPos + count)
    this.bufPos += count
    return slice
  }

  skip(n: number): boolean {
    let left = n
    while (left > 0) {
      const avail = this.buf.length - this.bufPos
      if (avail >= left) {
        this.bufPos += left
        return true
      }
      left -= avail
      this.bufPos = this.buf.length
      if (!this.fill(1)) return false
    }
    return true
  }
}

function readU16BE(b: Uint8Array, i: number): number {
  return (b[i] << 8) | b[i + 1]
}

function readU16LE(b: Uint8Array, i: number): number {
  return b[i] | (b[i + 1] << 8)
}

function readU32BE(b: Uint8Array, i: number): number {
  return ((b[i] << 24) | (b[i + 1] << 16) | (b[i + 2] << 8) | b[i + 3]) >>> 0
}

function readU32LE(b: Uint8Array, i: number): number {
  return (b[i] | (b[i + 1] << 8) | (b[i + 2] << 16) | (b[i + 3] << 24)) >>> 0
}

function readI32LE(b: Uint8Array, i: number): number {
  return b[i] | (b[i + 1] << 8) | (b[i + 2] << 16) | (b[i + 3] << 24)
}

function isJpegSofMarker(marker: number): boolean {
  return (marker >= 0xc0 && marker <= 0xc3)
    || (marker >= 0xc5 && marker <= 0xc7)
    || (marker >= 0xc9 && marker <= 0xcb)
    || (marker >= 0xcd && marker <= 0xcf)
}

function exifOrientation(bytes: Uint8Array): 'swap' | 'keep' | 'none' {
  if (bytes.length < 14) return 'none'
  // Check "Exif\0\0"
  if (
    bytes[0] !== 0x45 || bytes[1] !== 0x78 || bytes[2] !== 0x69
    || bytes[3] !== 0x66 || bytes[4] !== 0x00 || bytes[5] !== 0x00
  ) {
    return 'none'
  }
  const tiff = 6
  const le = bytes[tiff] === 0x49 && bytes[tiff + 1] === 0x49
  const be = bytes[tiff] === 0x4d && bytes[tiff + 1] === 0x4d
  if (!le && !be) return 'keep'
  const u16 = (i: number) => (le ? readU16LE(bytes, i) : readU16BE(bytes, i))
  const u32 = (i: number) => (le ? readU32LE(bytes, i) : readU32BE(bytes, i))
  if (u16(tiff + 2) !== 42) return 'keep'
  const ifd0Offset = u32(tiff + 4)
  const ifd0 = tiff + ifd0Offset
  if (ifd0 < tiff + 8 || ifd0 + 2 > bytes.length) return 'keep'
  const entries = u16(ifd0)
  for (let i = 0; i < entries; i++) {
    const entry = ifd0 + 2 + i * 12
    if (entry + 12 > bytes.length) break
    if (u16(entry) === 0x0112) {
      const type = u16(entry + 2)
      const count = u32(entry + 4)
      if (type === 3 && count === 1) {
        const orientation = u16(entry + 8)
        return orientation >= 5 && orientation <= 8 ? 'swap' : 'keep'
      }
      return 'keep'
    }
  }
  return 'keep'
}

function parseJpegInfo(payload: string): DataUriImageInfo | undefined {
  const reader = new Base64ByteReader(payload, MAX_JPEG_HEADER_SCAN_BYTES)
  const soi = reader.readBytes(2)
  if (!soi || soi[0] !== 0xff || soi[1] !== 0xd8) return undefined
  let sofSize: Size | undefined
  let swapped = false
  let seenApp1 = false
  const finish = (): DataUriImageInfo | undefined => {
    if (!sofSize) return undefined
    return swapped
      ? { width: sofSize.height, height: sofSize.width, format: 'jpeg', animated: false }
      : { width: sofSize.width, height: sofSize.height, format: 'jpeg', animated: false }
  }

  while (true) {
    let b = reader.readByte()
    if (b === undefined) return finish()
    if (b !== 0xff) return finish()
    while (b === 0xff) {
      b = reader.readByte()
      if (b === undefined) return finish()
    }
    const marker = b
    if (marker === 0xda || marker === 0xd9) {
      return finish()
    }
    if (marker === 0x01 || (marker >= 0xd0 && marker <= 0xd8)) continue
    const lenBytes = reader.readBytes(2)
    if (!lenBytes) return finish()
    const length = readU16BE(lenBytes, 0)
    if (length < 2) return finish()
    const payloadLen = length - 2
    if (marker === 0xe1 && !seenApp1) {
      // Match Fresco's JfifUtil.moveToAPP1EXIF, which inspects only the first
      // APP1 segment and treats non-Exif APP1 (e.g. XMP) as unrotated.
      seenApp1 = true
      const seg = reader.readBytes(payloadLen)
      if (!seg) return finish()
      swapped = exifOrientation(seg) === 'swap'
      if (sofSize) return finish()
    } else if (isJpegSofMarker(marker) && !sofSize) {
      if (payloadLen < 5) return undefined
      const head = reader.readBytes(5)
      if (!head) return undefined
      const height = readU16BE(head, 1)
      const width = readU16BE(head, 3)
      if (!(width > 0 && height > 0)) return undefined
      sofSize = { width, height }
      if (seenApp1) return finish()
      if (!reader.skip(payloadLen - 5)) return finish()
    } else if (!reader.skip(payloadLen)) {
      return finish()
    }
  }
}

function parseFixedHeaderInfo(bytes: Uint8Array): DataUriImageInfo | undefined {
  // PNG: 8-byte signature + IHDR chunk.
  if (
    bytes.length >= 24
    && bytes[0] === 0x89 && bytes[1] === 0x50 && bytes[2] === 0x4e && bytes[3] === 0x47
    && bytes[4] === 0x0d && bytes[5] === 0x0a && bytes[6] === 0x1a && bytes[7] === 0x0a
    && bytes[12] === 0x49 && bytes[13] === 0x48 && bytes[14] === 0x44 && bytes[15] === 0x52
  ) {
    const width = readU32BE(bytes, 16)
    const height = readU32BE(bytes, 20)
    return width > 0 && height > 0 ? { width, height, format: 'png', animated: false } : undefined
  }
  // GIF87a / GIF89a
  if (
    bytes.length >= 10
    && bytes[0] === 0x47 && bytes[1] === 0x49 && bytes[2] === 0x46 && bytes[3] === 0x38
    && (bytes[4] === 0x37 || bytes[4] === 0x39) && bytes[5] === 0x61
  ) {
    const width = readU16LE(bytes, 6)
    const height = readU16LE(bytes, 8)
    return width > 0 && height > 0 ? { width, height, format: 'gif', animated: true } : undefined
  }
  // WebP: RIFF....WEBP + VP8 / VP8L / VP8X
  if (
    bytes.length >= 25
    && bytes[0] === 0x52 && bytes[1] === 0x49 && bytes[2] === 0x46 && bytes[3] === 0x46
    && bytes[8] === 0x57 && bytes[9] === 0x45 && bytes[10] === 0x42 && bytes[11] === 0x50
    && bytes[12] === 0x56 && bytes[13] === 0x50 && bytes[14] === 0x38
  ) {
    const variant = bytes[15]
    if (variant === 0x20 && bytes.length >= 30 && bytes[23] === 0x9d && bytes[24] === 0x01 && bytes[25] === 0x2a) {
      const width = readU16LE(bytes, 26) & 0x3fff
      const height = readU16LE(bytes, 28) & 0x3fff
      return width > 0 && height > 0 ? { width, height, format: 'webp', animated: false } : undefined
    }
    if (variant === 0x4c && bytes[20] === 0x2f) {
      const bits = readU32LE(bytes, 21)
      const width = (bits & 0x3fff) + 1
      const height = ((bits >>> 14) & 0x3fff) + 1
      return width > 0 && height > 0 ? { width, height, format: 'webp', animated: false } : undefined
    }
    if (variant === 0x58 && bytes.length >= 30) {
      const animated = (bytes[20] & 0x02) !== 0
      const width = (bytes[24] | (bytes[25] << 8) | (bytes[26] << 16)) + 1
      const height = (bytes[27] | (bytes[28] << 8) | (bytes[29] << 16)) + 1
      return width > 0 && height > 0 ? { width, height, format: 'webp', animated } : undefined
    }
  }
  // BMP: "BM" + DIB header
  if (bytes.length >= 22 && bytes[0] === 0x42 && bytes[1] === 0x4d) {
    const dibSize = readU32LE(bytes, 14)
    if (dibSize === 12) {
      const width = readU16LE(bytes, 18)
      const height = readU16LE(bytes, 20)
      return width > 0 && height > 0 ? { width, height, format: 'bmp', animated: false } : undefined
    }
    if (dibSize >= 40 && bytes.length >= 26) {
      const width = readI32LE(bytes, 18)
      const height = Math.abs(readI32LE(bytes, 22))
      return width > 0 && height > 0 ? { width, height, format: 'bmp', animated: false } : undefined
    }
  }
  return undefined
}

/**
 * Reads intrinsic image dimensions and animation metadata from a base64 image
 * data URI header without decoding pixel data.
 */
export function dataUriImageInfo(uri: string): DataUriImageInfo | undefined {
  const match = DATA_URI_BASE64_PREFIX.exec(uri)
  if (!match) return undefined
  const payload = uri.slice(match[0].length)
  const head = new Base64ByteReader(payload, 32).readUpTo(32)
  if (head.length < 2) return undefined
  if (head[0] === 0xff && head[1] === 0xd8) {
    return parseJpegInfo(payload)
  }
  return parseFixedHeaderInfo(head)
}

/**
 * Reads intrinsic image dimensions from a base64 image data URI header without
 * decoding pixel data. Used on Android where Image.getSize() decodes the entire
 * bitmap for data: URIs.
 */
export function dataUriImageSize(uri: string): Size | undefined {
  const info = dataUriImageInfo(uri)
  return info ? { width: info.width, height: info.height } : undefined
}

export function displayedRect(
  state: ImageZoomState,
  viewport: Size,
  natural: Size,
): Rect {
  const fit = fittedBox(viewport, natural, state.rotation)
  const width = fit.width * state.scale
  const height = fit.height * state.scale
  const cx = viewport.width / 2 + state.tx
  const cy = viewport.height / 2 + state.ty
  return {
    x: cx - width / 2,
    y: cy - height / 2,
    width,
    height,
  }
}

export function canPan(state: ImageZoomState, viewport: Size, natural: Size): boolean {
  if (state.scale <= 1.01) return false
  const rect = displayedRect(state, viewport, natural)
  return rect.width > viewport.width + 1 || rect.height > viewport.height + 1
}

export function pointInImage(
  state: ImageZoomState,
  point: Point,
  viewport: Size,
  natural: Size,
): boolean {
  const rect = displayedRect(state, viewport, natural)
  if (rect.width <= 0 || rect.height <= 0) return false
  return (
    point.x >= rect.x &&
    point.x <= rect.x + rect.width &&
    point.y >= rect.y &&
    point.y <= rect.y + rect.height
  )
}

export function clampPan(
  state: ImageZoomState,
  viewport: Size,
  natural: Size,
  edgeInset = { top: 0, bottom: 0, horizontal: 0 },
): ImageZoomState {
  const scale = Math.max(MIN_ZOOM_SCALE, Math.min(state.scale, MAX_ZOOM_SCALE))
  if (scale <= 1.001 || viewport.width <= 0 || viewport.height <= 0) {
    return { ...state, scale: 1, tx: 0, ty: 0 }
  }
  const fit = fittedBox(viewport, natural, state.rotation)
  const dispW = fit.width * scale
  const dispH = fit.height * scale

  let tx = 0
  if (dispW > viewport.width) {
    const maxTx = (dispW - viewport.width) / 2 + edgeInset.horizontal
    tx = Math.max(-maxTx, Math.min(state.tx, maxTx))
  }

  let ty = 0
  if (dispH > viewport.height) {
    const maxDown = (dispH - viewport.height) / 2 + edgeInset.top
    const maxUp = (dispH - viewport.height) / 2 + edgeInset.bottom
    ty = Math.max(-maxUp, Math.min(state.ty, maxDown))
  }

  return { ...state, scale, tx, ty }
}

/**
 * Scales around an anchor point in viewport coordinates so the pixel beneath
 * the user's fingers or mouse cursor stays locked in place.
 */
export function zoomAt(
  state: ImageZoomState,
  nextScale: number,
  focal: Point,
  viewport: Size,
  natural: Size,
  edgeInset?: { top: number; bottom: number; horizontal: number },
): ImageZoomState {
  return zoomBetween(state, nextScale, focal, focal, viewport, natural, edgeInset)
}

function zoomBetween(
  state: ImageZoomState,
  nextScale: number,
  from: Point,
  to: Point,
  viewport: Size,
  natural: Size,
  edgeInset?: { top: number; bottom: number; horizontal: number },
): ImageZoomState {
  const s0 = Math.max(MIN_ZOOM_SCALE, state.scale)
  const s1 = Math.max(MIN_ZOOM_SCALE, Math.min(nextScale, MAX_ZOOM_SCALE))
  if (s1 <= 1.001) {
    return { ...state, scale: 1, tx: 0, ty: 0 }
  }
  const cx = viewport.width / 2
  const cy = viewport.height / 2
  const ratio = s1 / s0
  const tx = (to.x - cx) - (from.x - cx - state.tx) * ratio
  const ty = (to.y - cy) - (from.y - cy - state.ty) * ratio
  return clampPan({ ...state, scale: s1, tx, ty }, viewport, natural, edgeInset)
}

export function panBy(
  state: ImageZoomState,
  dx: number,
  dy: number,
  viewport: Size,
  natural: Size,
  edgeInset?: { top: number; bottom: number; horizontal: number },
): ImageZoomState {
  if (state.scale <= 1.001) return state
  return clampPan(
    { ...state, tx: state.tx + dx, ty: state.ty + dy },
    viewport,
    natural,
    edgeInset,
  )
}

export function pinchTransform(
  startState: ImageZoomState,
  startDistance: number,
  startMidpoint: Point,
  currentDistance: number,
  currentMidpoint: Point,
  viewport: Size,
  natural: Size,
  edgeInset?: { top: number; bottom: number; horizontal: number },
): ImageZoomState {
  if (startDistance <= 0 || currentDistance <= 0) return startState
  const targetScale = startState.scale * (currentDistance / startDistance)
  return zoomBetween(startState, targetScale, startMidpoint, currentMidpoint, viewport, natural, edgeInset)
}

/**
 * Toggles between Fit (1x) and an inspection scale anchored at the tap point.
 * Tall screenshots jump to fit-width so lines become readable immediately.
 */
export function doubleTapZoom(
  state: ImageZoomState,
  tap: Point,
  viewport: Size,
  natural: Size,
  edgeInset?: { top: number; bottom: number; horizontal: number },
): ImageZoomState {
  if (state.scale > MIN_ZOOM_SCALE + 0.001) {
    return { ...state, scale: 1, tx: 0, ty: 0 }
  }
  const rot = rotatedSize(natural, state.rotation)
  const fit = fittedBox(viewport, natural, state.rotation)
  let target = 2.5
  if (rot.width > 0 && rot.height / rot.width > 2.0 && fit.width > 0 && viewport.width > 0) {
    const widthFill = viewport.width / fit.width
    if (widthFill > MIN_ZOOM_SCALE + 0.001) {
      target = widthFill
    }
  }
  return zoomAt(state, target, tap, viewport, natural, edgeInset)
}

export function stepZoomIn(
  state: ImageZoomState,
  viewport: Size,
  natural: Size,
  edgeInset?: { top: number; bottom: number; horizontal: number },
): ImageZoomState {
  const next = ZOOM_STEPS.find(step => step > state.scale * 1.02) ?? MAX_ZOOM_SCALE
  return zoomAt(
    state,
    next,
    { x: viewport.width / 2, y: viewport.height / 2 },
    viewport,
    natural,
    edgeInset,
  )
}

export function stepZoomOut(
  state: ImageZoomState,
  viewport: Size,
  natural: Size,
  edgeInset?: { top: number; bottom: number; horizontal: number },
): ImageZoomState {
  let prev = MIN_ZOOM_SCALE
  for (let i = ZOOM_STEPS.length - 1; i >= 0; i--) {
    if (ZOOM_STEPS[i] < state.scale * 0.98) {
      prev = ZOOM_STEPS[i]
      break
    }
  }
  return zoomAt(
    state,
    prev,
    { x: viewport.width / 2, y: viewport.height / 2 },
    viewport,
    natural,
    edgeInset,
  )
}

export function rotateClockwise(
  state: ImageZoomState,
  viewport: Size,
  natural: Size,
  edgeInset?: { top: number; bottom: number; horizontal: number },
): ImageZoomState {
  const rotation = (state.rotation + 90) % 360
  return clampPan({ ...state, rotation }, viewport, natural, edgeInset)
}

export function zoomPercentLabel(scale: number): string {
  return `${Math.round(Math.max(MIN_ZOOM_SCALE, scale) * 100)}%`
}

export function touchDistance(a: Point, b: Point): number {
  return Math.hypot(b.x - a.x, b.y - a.y)
}

export function touchMidpoint(a: Point, b: Point): Point {
  return { x: (a.x + b.x) / 2, y: (a.y + b.y) / 2 }
}
