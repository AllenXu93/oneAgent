import assert from 'node:assert/strict'
import test from 'node:test'

import {
  MAX_NATIVE_DECODE_EDGE,
  MAX_ZOOM_SCALE,
  MIN_ZOOM_SCALE,
  androidFullDecode,
  canPan,
  clampPan,
  dataUriImageInfo,
  dataUriImageSize,
  displayedRect,
  doubleTapZoom,
  exceedsNativeDecodeBudget,
  fittedBox,
  initialZoomState,
  isAnimatedImageUri,
  nativeRenderScale,
  nextDecodePeakScale,
  panBy,
  pinchTransform,
  pointInImage,
  rotateClockwise,
  stepZoomIn,
  stepZoomOut,
  touchDistance,
  touchMidpoint,
  zoomAt,
  zoomPercentLabel,
} from '../src/lib/imageZoom.ts'

const phone = { width: 400, height: 800 }
const landscape = { width: 1600, height: 900 }
const tall = { width: 700, height: 2600 }
const inset = { top: 56, bottom: 72, horizontal: 16 }

test('fittedBox preserves aspect ratio and swaps dimensions on 90-degree rotations', () => {
  const fit0 = fittedBox(phone, landscape, 0)
  assert.equal(fit0.width, 400)
  assert.equal(fit0.height, 225)

  const fit90 = fittedBox(phone, landscape, 90)
  assert.equal(fit90.width, 400)
  assert.ok(Math.abs(fit90.height - (400 * 1600) / 900) < 0.01)
})

test('native decode scale grows in tiers and respects original pixel dimensions', () => {
  const fit = { width: 400, height: 300 }
  const original = { width: 2880, height: 2160 }
  assert.equal(nativeRenderScale(1, fit, original, 3), 1)
  assert.equal(nativeRenderScale(1.5, fit, original, 3), 2)
  assert.equal(nativeRenderScale(1.9, fit, original, 3), 2)
  assert.equal(nativeRenderScale(4, fit, original, 3), 2.4)
  assert.equal(nativeRenderScale(8, fit, original, 3), 2.4)
})

test('native decode scale keeps oversized images within the pixel budget', () => {
  const fit = { width: 512, height: 512 }
  const original = { width: 16000, height: 16000 }
  assert.equal(nativeRenderScale(8, fit, original, 2), 4)
})

test('native decode scale caps longest edge for tall screenshots and guards zero inputs', () => {
  const viewport = { width: 390, height: 844 }
  const screenshot = { width: 1170, height: 15600 }
  const fit = fittedBox(viewport, screenshot, 0)

  const scale3x = nativeRenderScale(6.16, fit, screenshot, 3)
  assert.ok(fit.height * scale3x * 3 <= MAX_NATIVE_DECODE_EDGE + 0.01)

  const scale2x = nativeRenderScale(6.16, fit, screenshot, 2)
  assert.ok(fit.height * scale2x * 2 <= MAX_NATIVE_DECODE_EDGE + 0.01)

  // Invalid or unmeasured dimensions never produce NaN or Infinity.
  assert.equal(nativeRenderScale(2, { width: 0, height: 0 }, screenshot, 3), 1)
  assert.equal(nativeRenderScale(2, fit, { width: 0, height: 0 }, 3), nativeRenderScale(2, fit, undefined, 3))
  assert.equal(nativeRenderScale(0, fit, screenshot, 3), 1)
  assert.equal(nativeRenderScale(2, fit, screenshot, 0), 1)
})

test('decode peak scale stays monotonic during pinch jitter and resets at Fit', () => {
  let peak = MIN_ZOOM_SCALE
  peak = nextDecodePeakScale(peak, 2.05)
  assert.equal(peak, 2.05)
  // Slight inward jitter across the 2.0 boundary keeps the higher decode tier.
  peak = nextDecodePeakScale(peak, 1.95)
  assert.equal(peak, 2.05)
  // Resetting to Fit releases the high-water tier back to 1x.
  peak = nextDecodePeakScale(peak, 1)
  assert.equal(peak, MIN_ZOOM_SCALE)
})

test('crossing Fit during an active pinch keeps the larger decode tier until release', () => {
  const fit = { width: 400, height: 300 }
  const original = { width: 4096, height: 3072 }
  let peak = MIN_ZOOM_SCALE
  for (const scale of [1.02, 1, 1.02, 1]) {
    peak = nextDecodePeakScale(peak, scale, true)
    assert.equal(nativeRenderScale(peak, fit, original, 2.75), 2)
  }
  assert.equal(nativeRenderScale(nextDecodePeakScale(peak, 1), fit, original, 2.75), 1)
})

test('zoomAt keeps the focal pixel stationary and clamps pan inside viewport edges', () => {
  const start = initialZoomState()
  const focal = { x: 260, y: 380 }
  const fit = fittedBox(phone, landscape, 0)
  const beforeX = (focal.x - phone.width / 2 - start.tx) / (fit.width * start.scale)
  const beforeY = (focal.y - phone.height / 2 - start.ty) / (fit.height * start.scale)

  // Scale to 4x where both axes exceed viewport dimensions (1600x900 > 400x800).
  const zoomed = zoomAt(start, 4, focal, phone, landscape, inset)
  assert.equal(zoomed.scale, 4)
  assert.equal(canPan(zoomed, phone, landscape), true)

  const afterX = (focal.x - phone.width / 2 - zoomed.tx) / (fit.width * zoomed.scale)
  const afterY = (focal.y - phone.height / 2 - zoomed.ty) / (fit.height * zoomed.scale)
  assert.ok(Math.abs(afterX - beforeX) < 1e-4)
  assert.ok(Math.abs(afterY - beforeY) < 1e-4)

  const clamped = clampPan({ ...zoomed, tx: 99999, ty: -99999 }, phone, landscape, inset)
  const rect = displayedRect(clamped, phone, landscape)
  assert.ok(rect.x <= inset.horizontal + 0.5)
  assert.ok(rect.y + rect.height >= phone.height - inset.bottom - 0.5)
})

test('pinchTransform scales and pans simultaneously around two fingers', () => {
  const start = initialZoomState()
  const a0 = { x: 140, y: 400 }
  const b0 = { x: 260, y: 400 }
  const a1 = { x: 90, y: 380 }
  const b1 = { x: 330, y: 380 }

  const next = pinchTransform(
    start,
    touchDistance(a0, b0),
    touchMidpoint(a0, b0),
    touchDistance(a1, b1),
    touchMidpoint(a1, b1),
    phone,
    landscape,
    inset,
  )
  assert.equal(next.scale, 2)
  assert.equal(next.tx, 10) // midpoint shifted +10px horizontally while overflowing horizontally
  assert.equal(next.ty, 0) // 225*2 = 450 < 800 vertically, so vertical axis stays centered

  // Pinching below minimum snaps cleanly back to Fit with zero translation.
  const reset = pinchTransform(next, 200, { x: 200, y: 400 }, 50, { x: 200, y: 400 }, phone, landscape, inset)
  assert.equal(reset.scale, MIN_ZOOM_SCALE)
  assert.equal(reset.tx, 0)
  assert.equal(reset.ty, 0)
})

test('pinch applies both finger motions before enforcing pan bounds', () => {
  const start = { ...initialZoomState(), scale: 2 }
  const next = pinchTransform(start, 100, { x: 200, y: 210 }, 200, { x: 200, y: 120 }, phone, landscape, inset)

  // The touched pixel starts 190 px above the displayed center. After
  // doubling the scale it is 380 px above the center, which can move to y=500.
  assert.deepEqual(next, { scale: 4, tx: 0, ty: 100, rotation: 0 })
})

test('doubleTapZoom jumps tall screenshots to readable width and resets on second tap', () => {
  const start = initialZoomState()
  const fit = fittedBox(phone, tall, 0)
  assert.ok(fit.width < phone.width * 0.6)

  const zoomed = doubleTapZoom(start, { x: 200, y: 300 }, phone, tall, inset)
  const rect = displayedRect(zoomed, phone, tall)
  assert.ok(Math.abs(rect.width - phone.width) < 0.01)

  const back = doubleTapZoom(zoomed, { x: 200, y: 300 }, phone, tall, inset)
  assert.equal(back.scale, 1)
  assert.equal(back.tx, 0)
  assert.equal(back.ty, 0)
})

test('double tap fits a very tall screenshot to the viewport width', () => {
  const viewport = { width: 390, height: 844 }
  const screenshot = { width: 1170, height: 15600 }
  const next = doubleTapZoom(initialZoomState(), { x: 195, y: 422 }, viewport, screenshot, inset)

  assert.ok(Math.abs(displayedRect(next, viewport, screenshot).width - 390) < 0.01)
  const longer = doubleTapZoom(initialZoomState(), { x: 195, y: 422 }, viewport, { width: 390, height: 10000 }, inset)
  assert.equal(longer.scale, MAX_ZOOM_SCALE)
})

test('step zoom, pan, rotate, hit-testing and percent formatting behave consistently', () => {
  let state = initialZoomState()
  assert.equal(zoomPercentLabel(state.scale), '100%')
  assert.equal(pointInImage(state, { x: 200, y: 400 }, phone, landscape), true)
  assert.equal(pointInImage(state, { x: 200, y: 30 }, phone, landscape), false)

  state = stepZoomIn(state, phone, landscape, inset)
  assert.equal(state.scale, 1.5)
  assert.equal(zoomPercentLabel(state.scale), '150%')

  state = panBy(state, -80, 0, phone, landscape, inset)
  assert.equal(state.tx, -80)

  state = rotateClockwise(state, phone, landscape, inset)
  assert.equal(state.rotation, 90)
  assert.equal(rotateClockwise(rotateClockwise(rotateClockwise(state, phone, landscape, inset), phone, landscape, inset), phone, landscape, inset).rotation, 0)

  for (let i = 0; i < 10; i++) state = stepZoomIn(state, phone, landscape, inset)
  assert.equal(state.scale, MAX_ZOOM_SCALE)

  for (let i = 0; i < 10; i++) state = stepZoomOut(state, phone, landscape, inset)
  assert.equal(state.scale, MIN_ZOOM_SCALE)
  assert.equal(state.tx, 0)
  assert.equal(state.ty, 0)
})

test('androidFullDecode bypasses Fresco 2048px cap safely for phone screenshots and zoomed images', () => {
  const screen = { width: 360, height: 800 } // 1080x2400 @ 3x
  const phoneShot = { width: 1080, height: 2400 }
  const fitShot = fittedBox(screen, phoneShot, 0)
  const scaleAtFit = nativeRenderScale(1, fitShot, phoneShot, 3)
  const scaleAt4x = nativeRenderScale(4, fitShot, phoneShot, 3)
  assert.equal(scaleAtFit, 1)
  assert.equal(scaleAt4x, 1)
  // Even when renderScale stays 1, a 1080x2400 screenshot needs full decode so
  // Fresco ResizeOptions (maxBitmapSize 2048) does not halve it to 540x1200.
  assert.equal(androidFullDecode(1, fitShot, phoneShot, 3, scaleAtFit), true)
  assert.equal(androidFullDecode(4, fitShot, phoneShot, 3, scaleAt4x), true)

  // Large 12MP camera photo stays downsampled at Fit, then unlocks full decode when zoomed.
  const photo = { width: 4000, height: 3000 }
  const fitPhoto = fittedBox(screen, photo, 0)
  assert.equal(androidFullDecode(1, fitPhoto, photo, 3, nativeRenderScale(1, fitPhoto, photo, 3)), false)
  assert.equal(androidFullDecode(1.5, fitPhoto, photo, 3, nativeRenderScale(1.5, fitPhoto, photo, 3)), true)

  // Tall screenshot within 16MP/8192px budget stays downsampled at Fit, unlocks at 2x.
  const tallShot = { width: 1170, height: 4680 }
  const fitTall = fittedBox({ width: 390, height: 844 }, tallShot, 0)
  assert.equal(androidFullDecode(1, fitTall, tallShot, 3, nativeRenderScale(1, fitTall, tallShot, 3)), false)
  assert.equal(androidFullDecode(2, fitTall, tallShot, 3, nativeRenderScale(2, fitTall, tallShot, 3)), true)

  // Ultra-tall screenshot exceeding decode edge/pixel budget never enables full decode.
  const giant = { width: 1170, height: 15600 }
  const fitGiant = fittedBox({ width: 390, height: 844 }, giant, 0)
  assert.equal(androidFullDecode(8, fitGiant, giant, 3, nativeRenderScale(8, fitGiant, giant, 3)), false)
  assert.equal(androidFullDecode(2, fitShot, undefined, 3, 2), false)
})

function bytesToDataUri(mime, bytes) {
  let bin = ''
  const chunk = 8192
  for (let i = 0; i < bytes.length; i += chunk) {
    const end = Math.min(bytes.length, i + chunk)
    let part = ''
    for (let j = i; j < end; j++) part += String.fromCharCode(bytes[j])
    bin += part
  }
  return `data:${mime};base64,${btoa(bin)}`
}

function asciiBytes(text) {
  return Uint8Array.from(text, ch => ch.charCodeAt(0))
}

test('dataUriImageSize and dataUriImageInfo parse PNG, GIF, WebP, BMP, and JPEG headers safely', () => {
  // PNG 1170 x 3600
  const png = new Uint8Array(24)
  png.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a], 0)
  png.set([0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52], 8)
  new DataView(png.buffer).setUint32(16, 1170, false)
  new DataView(png.buffer).setUint32(20, 3600, false)
  const pngUri = bytesToDataUri('image/png', png)
  assert.deepEqual(dataUriImageSize(pngUri), { width: 1170, height: 3600 })
  assert.deepEqual(dataUriImageInfo(pngUri), { width: 1170, height: 3600, format: 'png', animated: false })
  assert.deepEqual(dataUriImageSize(pngUri.replace('data:image/png;base64,', 'DATA:IMAGE/PNG;BASE64,\n  ')), { width: 1170, height: 3600 })

  // Minimal 10-byte GIF89a 640 x 480 and oversized 9000 x 2000 GIF
  const gif = new Uint8Array([0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x80, 0x02, 0xe0, 0x01])
  assert.deepEqual(dataUriImageInfo(bytesToDataUri('image/gif', gif)), { width: 640, height: 480, format: 'gif', animated: true })
  const hugeGif = new Uint8Array([0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x28, 0x23, 0xd0, 0x07]) // 9000 x 2000
  const hugeGifInfo = dataUriImageInfo(bytesToDataUri('image/gif', hugeGif))
  assert.deepEqual(hugeGifInfo, { width: 9000, height: 2000, format: 'gif', animated: true })
  assert.equal(exceedsNativeDecodeBudget(hugeGifInfo), true)
  assert.equal(isAnimatedImageUri('file:///cache/sample.gif?v=1'), true)
  assert.equal(isAnimatedImageUri('file:///cache/digest.anim.webp'), true)
  assert.equal(isAnimatedImageUri('file:///cache/digest.webp'), true)
  assert.equal(isAnimatedImageUri('file:///cache/digest.static.webp'), false)
  assert.equal(isAnimatedImageUri('data:image/webp;base64,invalid'), true)
  assert.equal(isAnimatedImageUri('content://media/picker/123', 'demo.GIF'), true)
  assert.equal(isAnimatedImageUri('content://media/picker/123', 'photo.static.webp'), false)
  assert.equal(isAnimatedImageUri('file:///cache/photo.png', 'photo.png'), false)

  // WebP VP8 (lossy) 1024 x 768
  const vp8 = new Uint8Array(30)
  vp8.set(asciiBytes('RIFF\0\0\0\0WEBPVP8 '), 0)
  vp8.set([0x9d, 0x01, 0x2a], 23)
  new DataView(vp8.buffer).setUint16(26, 1024, true)
  new DataView(vp8.buffer).setUint16(28, 768, true)
  assert.deepEqual(dataUriImageInfo(bytesToDataUri('image/webp', vp8)), { width: 1024, height: 768, format: 'webp', animated: false })

  // WebP VP8L (lossless) 800 x 600
  const vp8l = new Uint8Array(25)
  vp8l.set(asciiBytes('RIFF\0\0\0\0WEBPVP8L'), 0)
  vp8l[20] = 0x2f
  new DataView(vp8l.buffer).setUint32(21, ((800 - 1) | ((600 - 1) << 14)) >>> 0, true)
  assert.deepEqual(dataUriImageInfo(bytesToDataUri('image/webp', vp8l)), { width: 800, height: 600, format: 'webp', animated: false })

  // WebP VP8X (static vs animated ANIM flag)
  const vp8x = new Uint8Array(30)
  vp8x.set(asciiBytes('RIFF\0\0\0\0WEBPVP8X'), 0)
  const wMinus1 = 2048 - 1
  const hMinus1 = 4096 - 1
  vp8x[24] = wMinus1 & 0xff
  vp8x[25] = (wMinus1 >> 8) & 0xff
  vp8x[26] = (wMinus1 >> 16) & 0xff
  vp8x[27] = hMinus1 & 0xff
  vp8x[28] = (hMinus1 >> 8) & 0xff
  vp8x[29] = (hMinus1 >> 16) & 0xff
  assert.deepEqual(dataUriImageInfo(bytesToDataUri('image/webp', vp8x)), { width: 2048, height: 4096, format: 'webp', animated: false })
  vp8x[20] = 0x02 // ANIM flag
  assert.deepEqual(dataUriImageInfo(bytesToDataUri('image/webp', vp8x)), { width: 2048, height: 4096, format: 'webp', animated: true })

  // BMP BITMAPINFOHEADER with negative top-down height: 320 x -240 => 320 x 240
  const bmp = new Uint8Array(26)
  bmp[0] = 0x42
  bmp[1] = 0x4d
  new DataView(bmp.buffer).setUint32(14, 40, true)
  new DataView(bmp.buffer).setInt32(18, 320, true)
  new DataView(bmp.buffer).setInt32(22, -240, true)
  assert.deepEqual(dataUriImageInfo(bytesToDataUri('image/bmp', bmp)), { width: 320, height: 240, format: 'bmp', animated: false })

  // Helper to construct minimal JPEGs with optional APP1 EXIF (before or after SOF),
  // XMP APP1, and arbitrarily large COM metadata segments.
  function makeExifSegment(orientation, littleEndian) {
    const body = new Uint8Array(6 + 8 + 2 + 12 + 4 + 9)
    body.set([0x45, 0x78, 0x69, 0x66, 0x00, 0x00], 0)
    body.set(littleEndian ? [0x49, 0x49] : [0x4d, 0x4d], 6)
    const dv = new DataView(body.buffer)
    dv.setUint16(8, 42, littleEndian)
    dv.setUint32(10, 8, littleEndian)
    dv.setUint16(14, 1, littleEndian)
    dv.setUint16(16, 0x0112, littleEndian)
    dv.setUint16(18, 3, littleEndian)
    dv.setUint32(20, 1, littleEndian)
    dv.setUint16(24, orientation, littleEndian)
    // Embedded thumbnail SOF0 (160x120) inside APP1 must be skipped by segment length.
    body.set([0xff, 0xc0, 0x00, 0x07, 0x08, 0x00, 0x78, 0x00, 0xa0], 32)
    const segLen = body.length + 2
    const seg = new Uint8Array(4 + body.length)
    seg.set([0xff, 0xe1, (segLen >> 8) & 0xff, segLen & 0xff], 0)
    seg.set(body, 4)
    return seg
  }

  function makeCommentSegment(payloadBytes) {
    const segLen = payloadBytes + 2
    const seg = new Uint8Array(4 + payloadBytes)
    seg.set([0xff, 0xfe, (segLen >> 8) & 0xff, segLen & 0xff], 0)
    seg.fill(0x41, 4)
    return seg
  }

  function makeXmpSegment() {
    const body = asciiBytes('http://ns.adobe.com/xap/1.0/\0<x:xmpmeta/>')
    const segLen = body.length + 2
    const seg = new Uint8Array(4 + body.length)
    seg.set([0xff, 0xe1, (segLen >> 8) & 0xff, segLen & 0xff], 0)
    seg.set(body, 4)
    return seg
  }

  function concatChunks(chunks) {
    let total = 0
    for (const c of chunks) total += c.length
    const out = new Uint8Array(total)
    let offset = 0
    for (const c of chunks) {
      out.set(c, offset)
      offset += c.length
    }
    return out
  }

  function makeJpeg(width, height, {
    sof = 0xc0,
    orientation,
    littleEndian = true,
    exifAfterSof = false,
    xmpBeforeExif = false,
    commentSizes = [],
    trailingCommentSizes = [],
  } = {}) {
    const chunks = [new Uint8Array([0xff, 0xd8])]
    for (const size of commentSizes) chunks.push(makeCommentSegment(size))
    if (xmpBeforeExif) chunks.push(makeXmpSegment())
    if (orientation !== undefined && !exifAfterSof) {
      chunks.push(makeExifSegment(orientation, littleEndian))
    }
    chunks.push(new Uint8Array([
      0xff, sof, 0x00, 0x0b, 0x08,
      (height >> 8) & 0xff, height & 0xff,
      (width >> 8) & 0xff, width & 0xff,
      0x01, 0x01, 0x11, 0x00,
    ]))
    if (orientation !== undefined && exifAfterSof) {
      chunks.push(makeExifSegment(orientation, littleEndian))
    }
    for (const size of trailingCommentSizes) chunks.push(makeCommentSegment(size))
    chunks.push(new Uint8Array([0xff, 0xda, 0x00, 0x08, 0x01, 0x01, 0x00, 0x00, 0x3f, 0x00, 0xff, 0xd9]))
    return concatChunks(chunks)
  }

  assert.deepEqual(dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(1600, 1200))), { width: 1600, height: 1200 })
  assert.deepEqual(dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(2000, 1000, { sof: 0xc2 }))), { width: 2000, height: 1000 })
  // EXIF orientation 6 (90° CW, little-endian) swaps width/height and skips embedded thumbnail SOF0
  assert.deepEqual(
    dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(4032, 3024, { orientation: 6, littleEndian: true }))),
    { width: 3024, height: 4032 },
  )
  // EXIF APP1 placed AFTER SOF0 must still swap width/height to match Android/Fresco
  assert.deepEqual(
    dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(1600, 800, { orientation: 6, exifAfterSof: true }))),
    { width: 800, height: 1600 },
  )
  // Two 55 KiB comment segments (> 96 KiB) before SOF0 + EXIF APP1 after SOF0
  assert.deepEqual(
    dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(1600, 800, {
      orientation: 6,
      exifAfterSof: true,
      commentSizes: [55 * 1024, 55 * 1024],
    }))),
    { width: 800, height: 1600 },
  )
  // XMP APP1 before EXIF APP1 matches Android Fresco JfifUtil (inspects only first APP1 => unrotated)
  assert.deepEqual(
    dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(1600, 800, {
      orientation: 6,
      xmpBeforeExif: true,
    }))),
    { width: 1600, height: 800 },
  )
  // Large trailing comments (> 4.26 MiB) after EXIF + SOF never discard already-parsed dimensions
  assert.deepEqual(
    dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(1600, 800, {
      orientation: 6,
      trailingCommentSizes: Array.from({ length: 72 }, () => 64 * 1024 - 16),
    }))),
    { width: 800, height: 1600 },
  )
  // EXIF orientation 8 (270° CW, big-endian) swaps width/height
  assert.deepEqual(
    dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(3000, 2000, { orientation: 8, littleEndian: false }))),
    { width: 2000, height: 3000 },
  )
  // EXIF orientation 1 keeps width/height
  assert.deepEqual(
    dataUriImageSize(bytesToDataUri('image/jpeg', makeJpeg(4032, 3024, { orientation: 1 }))),
    { width: 4032, height: 3024 },
  )

  // Malformed or non-base64 inputs safely return undefined
  assert.equal(dataUriImageSize('file:///tmp/photo.png'), undefined)
  assert.equal(dataUriImageSize('data:image/png;base64,!!!'), undefined)
  assert.equal(dataUriImageSize('data:image/png;base64,AAAA'), undefined)
  assert.equal(dataUriImageSize('data:text/plain;base64,aGVsbG8='), undefined)
})
