import { type ComponentRef, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Animated, Image, PanResponder, PixelRatio, Platform, Pressable, StyleSheet, Text, View, type GestureResponderEvent, type LayoutChangeEvent } from 'react-native'
import { Minus, Plus, RotateCw } from 'lucide-react-native'

import { useTheme } from '@/lib/theme'
import {
  MAX_ZOOM_SCALE,
  MIN_ZOOM_SCALE,
  androidFullDecode,
  canPan,
  clampPan,
  dataUriImageInfo,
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
  type ImageZoomState,
  type Point,
  type Size,
} from '@/lib/imageZoom'

const EDGE_INSET = { top: 56, bottom: 72, horizontal: 16 }
const ZERO_SIZE: Size = { width: 0, height: 0 }
const INITIAL_ZOOM = initialZoomState()
const DOUBLE_TAP_INTERVAL = 280

export interface ZoomableImageProps {
  uri: string
  /** Optional filename hint used for format detection (e.g. extensionless content URIs). */
  fileName?: string
  /** Changing resetKey resets zoom/pan/rotation (e.g. when switching gallery items). */
  resetKey?: string
  /** Optional dark backdrop style (true in frameless lightbox, false when embedded). */
  darkSurface?: boolean
  /** Whether to show the floating bottom zoom control capsule. */
  showControls?: boolean
  /** Enable keyboard shortcuts (+/-/0/R) on web. */
  keyboardEnabled?: boolean
  /** Extra bottom clearance for the floating zoom capsule (e.g. SafeArea bottom inset). */
  controlsBottom?: number
  onNaturalSize?: (size: Size) => void
  onError?: () => void
  onTapImage?: () => void
  onTapBackdrop?: () => void
  onSwipeDown?: () => void
  backdropColor?: string
}

export function ZoomableImage({
  uri,
  fileName,
  resetKey,
  darkSurface = true,
  showControls = true,
  keyboardEnabled = false,
  controlsBottom = 18,
  onNaturalSize,
  onError,
  onTapImage,
  onTapBackdrop,
  onSwipeDown,
  backdropColor,
}: ZoomableImageProps) {
  const { reduceMotion } = useTheme()
  const [dragY] = useState(() => new Animated.Value(0))
  const swipeRef = useRef({ onSwipeDown, reduceMotion })
  const android = Platform.OS === 'android'
  const effectiveKey = resetKey ?? uri
  const dataUriInfo = useMemo(
    () => (android && /^data:/i.test(uri) ? dataUriImageInfo(uri) : undefined),
    [android, uri],
  )
  const dataUriSize = useMemo<Size | undefined>(
    () => (dataUriInfo ? { width: dataUriInfo.width, height: dataUriInfo.height } : undefined),
    [dataUriInfo],
  )

  const [prevKey, setPrevKey] = useState(effectiveKey)
  const [viewport, setViewport] = useState<Size>(ZERO_SIZE)
  const [naturalState, setNaturalState] = useState<{
    key: string
    uri: string
    size: Size
    intrinsic?: boolean
  }>({
    key: effectiveKey,
    uri,
    size: ZERO_SIZE,
  })
  const [zoomState, setZoomState] = useState<{
    key: string
    value: ImageZoomState
    decodePeak: number
  }>(() => ({
    key: effectiveKey,
    value: INITIAL_ZOOM,
    decodePeak: MIN_ZOOM_SCALE,
  }))
  const [gifProbeFailedUri, setGifProbeFailedUri] = useState<string | null>(null)

  // Reset stored zoom state immediately when switching gallery items so fast
  // A -> B -> A round-trips (while B is still loading) cannot revive A's zoom.
  if (prevKey !== effectiveKey) {
    setPrevKey(effectiveKey)
    setZoomState({ key: effectiveKey, value: INITIAL_ZOOM, decodePeak: MIN_ZOOM_SCALE })
    setNaturalState(
      naturalState.uri === uri
        ? { ...naturalState, key: effectiveKey }
        : { key: effectiveKey, uri, size: ZERO_SIZE },
    )
    setGifProbeFailedUri(null)
  }

  const natural = dataUriSize ?? (naturalState.key === effectiveKey ? naturalState.size : ZERO_SIZE)
  const zoom = zoomState.key === effectiveKey ? zoomState.value : INITIAL_ZOOM
  const decodePeak = zoomState.key === effectiveKey ? zoomState.decodePeak : MIN_ZOOM_SCALE

  const stateRef = useRef(zoom)
  const viewportRef = useRef(viewport)
  const naturalRef = useRef(natural)
  const naturalMetaRef = useRef<{ key: string; uri: string; intrinsic: boolean } | undefined>(undefined)
  const resetKeyRef = useRef(effectiveKey)
  const uriRef = useRef(uri)
  const originRef = useRef<Point>({ x: 0, y: 0 })
  const hostRef = useRef<ComponentRef<typeof View>>(null)
  const onNaturalSizeRef = useRef(onNaturalSize)
  const tapCallbacksRef = useRef({ onTapImage, onTapBackdrop })

  // Keep every event-facing ref synchronized in the same layout phase so an
  // immediate onLoad/onLayout after switching resetKey never clamps against
  // the previous image's zoom or rotation.
  useLayoutEffect(() => {
    stateRef.current = zoom
    viewportRef.current = viewport
    naturalRef.current = natural
    resetKeyRef.current = effectiveKey
    uriRef.current = uri
    onNaturalSizeRef.current = onNaturalSize
    tapCallbacksRef.current = { onTapImage, onTapBackdrop }
    swipeRef.current = { onSwipeDown, reduceMotion }
  }, [zoom, viewport, natural, effectiveKey, uri, onNaturalSize, onTapImage, onTapBackdrop, onSwipeDown, reduceMotion])

  const gestureRef = useRef<{
    mode: 'none' | 'pan' | 'pinch' | 'dismiss'
    moved: boolean
    lastDragAt: number
    startState: ImageZoomState
    startPoint: Point
    startDistance: number
    startMidpoint: Point
    lastTap: { time: number; point: Point } | null
    singleTapTimer: ReturnType<typeof setTimeout> | null
  }>({
    mode: 'none',
    moved: false,
    lastDragAt: 0,
    startState: initialZoomState(),
    startPoint: { x: 0, y: 0 },
    startDistance: 0,
    startMidpoint: { x: 0, y: 0 },
    lastTap: null,
    singleTapTimer: null,
  })

  const applyZoom = useCallback((next: ImageZoomState) => {
    stateRef.current = next
    const key = resetKeyRef.current
    const gestureActive = gestureRef.current.mode !== 'none'
    setZoomState(prev => {
      const basePeak = prev.key === key ? prev.decodePeak : MIN_ZOOM_SCALE
      return {
        key,
        value: next,
        decodePeak: nextDecodePeakScale(basePeak, next.scale, gestureActive),
      }
    })
  }, [])

  useLayoutEffect(() => {
    if (dataUriSize) {
      naturalMetaRef.current = { key: effectiveKey, uri, intrinsic: true }
    } else if (naturalMetaRef.current && naturalMetaRef.current.uri !== uri) {
      naturalMetaRef.current = undefined
    } else if (naturalMetaRef.current) {
      naturalMetaRef.current = { ...naturalMetaRef.current, key: effectiveKey }
    }
  }, [effectiveKey, uri, dataUriSize])

  useLayoutEffect(() => {
    const gesture = gestureRef.current
    dragY.setValue(0)
    return () => {
      dragY.stopAnimation()
      if (gesture.singleTapTimer !== null) clearTimeout(gesture.singleTapTimer)
      gesture.singleTapTimer = null
      gesture.lastTap = null
      gesture.mode = 'none'
      gesture.moved = false
    }
  }, [effectiveKey, dragY])

  const resetDrag = () => {
    if (swipeRef.current.reduceMotion) dragY.setValue(0)
    else Animated.spring(dragY, {
      toValue: 0, speed: 24, bounciness: 0, useNativeDriver: true,
    }).start()
  }

  const markMoved = () => {
    const g = gestureRef.current
    g.moved = true
    if (g.singleTapTimer !== null) clearTimeout(g.singleTapTimer)
    g.singleTapTimer = null
    g.lastTap = null
  }

  const beginPinch = (points: Point[]) => {
    const g = gestureRef.current
    markMoved()
    dragY.setValue(0)
    g.mode = 'pinch'
    g.startState = stateRef.current
    g.startDistance = touchDistance(points[0], points[1])
    g.startMidpoint = touchMidpoint(points[0], points[1])
  }

  const touchPoints = (event: GestureResponderEvent): Point[] => {
    const raw = event.nativeEvent.touches
    if (raw && raw.length > 0) {
      const first = raw[0]
      if (
        typeof first.pageX === 'number' &&
        typeof first.locationX === 'number' &&
        typeof first.pageY === 'number' &&
        typeof first.locationY === 'number'
      ) {
        originRef.current = { x: first.pageX - first.locationX, y: first.pageY - first.locationY }
      }
      return raw.map(touch => ({
        x: touch.pageX - originRef.current.x,
        y: touch.pageY - originRef.current.y,
      }))
    }
    const ne = event.nativeEvent
    if (typeof ne.locationX === 'number' && typeof ne.locationY === 'number') {
      return [{ x: ne.locationX, y: ne.locationY }]
    }
    return [{
      x: (ne.pageX ?? 0) - originRef.current.x,
      y: (ne.pageY ?? 0) - originRef.current.y,
    }]
  }

  // The handlers below run on touch, never while rendering; the rule cannot
  // see that once they are handed to PanResponder.
  // eslint-disable-next-line react-hooks/refs
  const [panResponder] = useState(() =>
    PanResponder.create({
      onStartShouldSetPanResponder: () => true,
      onMoveShouldSetPanResponder: (_evt, gs) => Math.hypot(gs.dx, gs.dy) > 3,
      onPanResponderTerminationRequest: () => false,
      onPanResponderGrant: event => {
        const g = gestureRef.current
        const points = touchPoints(event)
        g.moved = false
        g.startState = stateRef.current
        if (points.length >= 2) {
          beginPinch(points)
        } else {
          g.mode = 'pan'
          g.startPoint = points[0] ?? { x: viewportRef.current.width / 2, y: viewportRef.current.height / 2 }
        }
      },
      onPanResponderStart: event => {
        // Disarm a drag even when the second finger lifts before the next move.
        const { mode } = gestureRef.current
        if (mode !== 'none' && mode !== 'pinch' && event.nativeEvent.touches?.length >= 2) {
          beginPinch(touchPoints(event))
        }
      },
      onPanResponderMove: event => {
        const g = gestureRef.current
        if (g.mode === 'none') return
        const points = touchPoints(event)
        const vp = viewportRef.current
        const nat = naturalRef.current
        if (points.length >= 2) {
          const dist = touchDistance(points[0], points[1])
          const mid = touchMidpoint(points[0], points[1])
          if (g.mode !== 'pinch') return beginPinch(points)
          applyZoom(pinchTransform(g.startState, g.startDistance, g.startMidpoint, dist, mid, vp, nat, EDGE_INSET))
          return
        }
        const pt = points[0]
        if (!pt) return
        if (g.mode === 'pinch') {
          // One finger lifted after pinch: re-anchor cleanly for single-finger pan.
          g.mode = 'pan'
          g.startState = stateRef.current
          g.startPoint = pt
          return
        }
        const dx = pt.x - g.startPoint.x
        const dy = pt.y - g.startPoint.y
        if (!g.moved && Math.hypot(dx, dy) > 6) {
          markMoved()
          // Lock once per touch. Horizontal drags and post-pinch pans never dismiss.
          if (Platform.OS !== 'web' && swipeRef.current.onSwipeDown &&
            g.startState.scale === MIN_ZOOM_SCALE && dy > Math.abs(dx) * 1.25) {
            g.mode = 'dismiss'
          }
        }
        if (g.mode === 'dismiss') {
          g.lastDragAt = event.nativeEvent.timestamp
          dragY.setValue(Math.max(0, dy))
        } else if (g.moved && stateRef.current.scale > 1.01) {
          applyZoom(panBy(g.startState, dx, dy, vp, nat, EDGE_INSET))
        }
      },
      onPanResponderRelease: (event, { dx, dy, vy }) => {
        const g = gestureRef.current
        if (g.mode === 'none') return
        if (g.mode === 'dismiss') {
          g.mode = 'none'
          const limit = Math.max(72, Math.min(144, viewportRef.current.height * 0.16))
          const dismiss = swipeRef.current.onSwipeDown
          // PanResponder retains the last velocity even after a stationary hold.
          const flick = dy >= 36 && vy >= 0.85 && event.nativeEvent.timestamp - g.lastDragAt < 100
          if (dismiss && stateRef.current.scale === MIN_ZOOM_SCALE && dy > Math.abs(dx) &&
            (dy >= limit || flick)) {
            dismiss()
          } else {
            resetDrag()
          }
          return
        }
        const wasTap = !g.moved && g.mode === 'pan'
        const pt = touchPoints(event)[0] ?? g.startPoint
        g.mode = 'none'
        g.moved = false
        if (!wasTap) {
          if (stateRef.current.scale === MIN_ZOOM_SCALE) applyZoom(stateRef.current)
          return
        }

        const now = typeof event.nativeEvent.timestamp === 'number' && event.nativeEvent.timestamp > 0
          ? event.nativeEvent.timestamp
          : Date.now()
        const inside = pointInImage(stateRef.current, pt, viewportRef.current, naturalRef.current)
        if (!inside) {
          if (g.singleTapTimer !== null) clearTimeout(g.singleTapTimer)
          g.singleTapTimer = null
          g.lastTap = null
          tapCallbacksRef.current.onTapBackdrop?.()
          return
        }
        const prev = g.lastTap
        if (prev && now - prev.time < DOUBLE_TAP_INTERVAL && touchDistance(pt, prev.point) < 34) {
          if (g.singleTapTimer !== null) clearTimeout(g.singleTapTimer)
          g.singleTapTimer = null
          g.lastTap = null
          applyZoom(doubleTapZoom(stateRef.current, pt, viewportRef.current, naturalRef.current, EDGE_INSET))
          return
        }

        g.lastTap = { time: now, point: pt }
        if (g.singleTapTimer !== null) clearTimeout(g.singleTapTimer)
        g.singleTapTimer = setTimeout(() => {
          g.singleTapTimer = null
          g.lastTap = null
          tapCallbacksRef.current.onTapImage?.()
        }, DOUBLE_TAP_INTERVAL)
      },
      onPanResponderTerminate: () => {
        if (gestureRef.current.mode === 'dismiss') resetDrag()
        gestureRef.current.mode = 'none'
        gestureRef.current.moved = false
        if (stateRef.current.scale === MIN_ZOOM_SCALE) applyZoom(stateRef.current)
      },
    }),
  )

  // Web wheel/trackpad zoom + keyboard shortcuts.
  useEffect(() => {
    if (Platform.OS !== 'web') return
    const node = hostRef.current as unknown as HTMLElement | null
    if (!node || typeof node.addEventListener !== 'function') return
    const onWheel = (event: WheelEvent) => {
      if (!event.deltaY) return
      event.preventDefault()
      const rect = node.getBoundingClientRect()
      const focal = { x: event.clientX - rect.left, y: event.clientY - rect.top }
      const sens = event.ctrlKey ? 0.009 : 0.004
      const factor = Math.exp(-event.deltaY * sens)
      applyZoom(zoomAt(stateRef.current, stateRef.current.scale * factor, focal, viewportRef.current, naturalRef.current, EDGE_INSET))
    }
    node.addEventListener('wheel', onWheel, { passive: false })
    return () => node.removeEventListener('wheel', onWheel)
  }, [applyZoom])

  useEffect(() => {
    if (Platform.OS !== 'web' || !keyboardEnabled || typeof window === 'undefined') return
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === '+' || event.key === '=') {
        event.preventDefault()
        applyZoom(stepZoomIn(stateRef.current, viewportRef.current, naturalRef.current, EDGE_INSET))
      } else if (event.key === '-') {
        event.preventDefault()
        applyZoom(stepZoomOut(stateRef.current, viewportRef.current, naturalRef.current, EDGE_INSET))
      } else if (event.key === '0') {
        event.preventDefault()
        applyZoom({ ...stateRef.current, scale: 1, tx: 0, ty: 0 })
      } else if (event.key === 'r' || event.key === 'R') {
        event.preventDefault()
        applyZoom(rotateClockwise(stateRef.current, viewportRef.current, naturalRef.current, EDGE_INSET))
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [keyboardEnabled, applyZoom])

  const handleLayout = useCallback((event: LayoutChangeEvent) => {
    const { width, height } = event.nativeEvent.layout
    if (width <= 0 || height <= 0) return
    const nextVp = { width, height }
    viewportRef.current = nextVp
    setViewport(nextVp)
    applyZoom(clampPan(stateRef.current, nextVp, naturalRef.current, EDGE_INSET))
  }, [applyZoom])

  const updateNaturalSize = useCallback((size: Size, key: string, sourceUri: string, intrinsic: boolean) => {
    if (key !== resetKeyRef.current || sourceUri !== uriRef.current || !(size.width > 0 && size.height > 0)) return
    const meta = naturalMetaRef.current
    if (meta?.uri === sourceUri && meta.key === key && (meta.intrinsic || !intrinsic)) return
    naturalRef.current = size
    naturalMetaRef.current = { key, uri: sourceUri, intrinsic }
    setNaturalState({ key, uri: sourceUri, size, intrinsic })
    onNaturalSizeRef.current?.(size)
    applyZoom(clampPan(stateRef.current, viewportRef.current, size, EDGE_INSET))
  }, [applyZoom])

  useEffect(() => {
    if (dataUriSize) {
      onNaturalSizeRef.current?.(dataUriSize)
    }
  }, [dataUriSize, effectiveKey, uri])

  useEffect(() => {
    if (Platform.OS === 'web') return
    // Android Image.getSize decodes the full bitmap for data URIs; header
    // parsing in dataUriInfo already provides intrinsic dimensions safely.
    if (android && /^data:/i.test(uri)) return
    let active = true
    void Image.getSize(uri).then(size => {
      if (!active) return
      if (size.width > 0 && size.height > 0) {
        setGifProbeFailedUri(prev => (prev === uri ? null : prev))
        updateNaturalSize(size, effectiveKey, uri, true)
      } else {
        setGifProbeFailedUri(uri)
      }
    }, () => {
      // Fall back to onLoad for static images, and fail closed for animated candidates.
      if (active) setGifProbeFailedUri(uri)
    })
    return () => { active = false }
  }, [android, uri, effectiveKey, updateNaturalSize])

  const handleLoad = useCallback((event: {
    nativeEvent: { source?: Size & { uri?: string }; target?: HTMLImageElement }
  }) => {
    const { source, target } = event.nativeEvent
    if (Platform.OS === 'web') {
      if (target?.getAttribute('src') === uri) {
        updateNaturalSize({ width: target.naturalWidth, height: target.naturalHeight }, effectiveKey, uri, true)
      }
    } else if (source?.uri === uri) {
      updateNaturalSize(source, effectiveKey, uri, false)
    }
  }, [effectiveKey, uri, updateNaturalSize])

  const fit = fittedBox(viewport, natural, zoom.rotation)
  const swapped = ((zoom.rotation % 360) + 360) % 360 % 180 !== 0
  const imgWidth = fit.width > 0 ? (swapped ? fit.height : fit.width) : viewport.width
  const imgHeight = fit.height > 0 ? (swapped ? fit.width : fit.height) : viewport.height
  const original = dataUriSize
    ?? (naturalState.intrinsic && naturalState.key === effectiveKey && naturalState.uri === uri
      ? naturalState.size
      : undefined)
  // Fresco's animated decoders (e.g. GIF) ignore ResizeOptions downsampling and
  // allocate full-resolution frame bitmaps. Probe dimensions first and refuse
  // oversized animated images before mounting <Image>.
  const animatedCandidate = android && (
    dataUriInfo ? dataUriInfo.animated : isAnimatedImageUri(uri, fileName)
  )
  const isDataUri = /^data:/i.test(uri)
  const animatedProbeFailed = animatedCandidate && !original && (
    (isDataUri && !dataUriInfo)
    || gifProbeFailedUri === uri
  )
  const unsafeAnimated = animatedCandidate && (animatedProbeFailed || exceedsNativeDecodeBudget(original))
  const waitingAnimatedProbe = animatedCandidate && !isDataUri && !original && gifProbeFailedUri !== uri
  const density = PixelRatio.get()
  const renderScale = Platform.OS === 'web'
    ? 1
    : nativeRenderScale(decodePeak, { width: imgWidth, height: imgHeight }, original, density)
  // iOS requests its decode size through layout. Android uses resizeMultiplier
  // because a single-source image may keep its old request on layout changes.
  const layoutScale = android ? 1 : renderScale
  const fullDecode = android && androidFullDecode(
    decodePeak,
    { width: imgWidth, height: imgHeight },
    original,
    density,
    renderScale,
  )
  const zoomedOut = zoom.scale <= MIN_ZOOM_SCALE + 0.01
  const zoomedMax = zoom.scale >= MAX_ZOOM_SCALE - 0.01
  const overflowing = canPan(zoom, viewport, natural)

  return (
    <View ref={hostRef} onLayout={handleLayout} style={styles.root}>
      {backdropColor ? (
        <Animated.View pointerEvents="none" style={[StyleSheet.absoluteFill, {
          backgroundColor: backdropColor,
          opacity: dragY.interpolate({
            inputRange: [0, Math.max(180, viewport.height * 0.45)], outputRange: [1, 0.15], extrapolate: 'clamp',
          }),
        }]} />
      ) : null}
      {unsafeAnimated ? (
        <>
          <Pressable style={StyleSheet.absoluteFill} onPress={onTapBackdrop} />
          <View style={styles.unsafeCard}>
            <Text style={styles.unsafeText}>
              {original
                ? `动图尺寸超出安全预览上限（${Math.round(original.width)} × ${Math.round(original.height)}）`
                : '无法确认动图尺寸，已停止预览以防内存超限'}
            </Text>
          </View>
        </>
      ) : viewport.width > 0 && viewport.height > 0 && !waitingAnimatedProbe ? (
        <Animated.View
          pointerEvents="none"
          style={[
            styles.stage,
            {
              width: imgWidth * layoutScale,
              height: imgHeight * layoutScale,
              borderRadius: overflowing ? 0 : 8,
              backgroundColor: darkSurface ? 'rgba(236,238,242,0.94)' : 'transparent',
              transform: [
                { translateX: zoom.tx },
                { translateY: zoom.scale === MIN_ZOOM_SCALE && onSwipeDown ? dragY : zoom.ty },
                { scale: zoom.scale / layoutScale },
                { rotate: `${zoom.rotation}deg` },
              ],
            },
          ]}
        >
          <Image
            source={{ uri }}
            onLoad={handleLoad}
            onError={onError}
            resizeMode="contain"
            resizeMethod={android ? (fullDecode ? 'none' : 'resize') : undefined}
            resizeMultiplier={android ? (fullDecode ? 1 : renderScale) : undefined}
            fadeDuration={android ? 0 : undefined}
            style={styles.image}
          />
        </Animated.View>
      ) : null}

      {/* Untransformed full-viewport gesture layer keeps touch coordinates exact. */}
      {!unsafeAnimated ? (
        <View
          {...panResponder.panHandlers}
          style={[
            StyleSheet.absoluteFill,
            Platform.OS === 'web'
              ? ({ cursor: overflowing ? 'grab' : 'zoom-in', touchAction: 'none' } as object)
              : null,
          ]}
        />
      ) : null}

      {showControls && !unsafeAnimated ? (
        <View style={[styles.capsuleWrap, { bottom: controlsBottom }]} pointerEvents="box-none">
          <View style={styles.capsule}>
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="缩小"
              disabled={zoomedOut}
              onPress={() => applyZoom(stepZoomOut(stateRef.current, viewportRef.current, naturalRef.current, EDGE_INSET))}
              style={({ pressed }) => [styles.iconBtn, pressed && !zoomedOut ? styles.btnPressed : null]}
            >
              <Minus size={16} color={zoomedOut ? 'rgba(255,255,255,0.3)' : '#F4F6FA'} />
            </Pressable>
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="切换缩放比例"
              onPress={() => {
                if (zoomedOut) {
                  applyZoom(zoomAt(stateRef.current, 2, { x: viewportRef.current.width / 2, y: viewportRef.current.height / 2 }, viewportRef.current, naturalRef.current, EDGE_INSET))
                } else {
                  applyZoom({ ...stateRef.current, scale: 1, tx: 0, ty: 0 })
                }
              }}
              style={({ pressed }) => [styles.pctBtn, pressed ? styles.btnPressed : null]}
            >
              <Text style={styles.pctText}>{zoomPercentLabel(zoom.scale)}</Text>
            </Pressable>
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="放大"
              disabled={zoomedMax}
              onPress={() => applyZoom(stepZoomIn(stateRef.current, viewportRef.current, naturalRef.current, EDGE_INSET))}
              style={({ pressed }) => [styles.iconBtn, pressed && !zoomedMax ? styles.btnPressed : null]}
            >
              <Plus size={16} color={zoomedMax ? 'rgba(255,255,255,0.3)' : '#F4F6FA'} />
            </Pressable>
            <View style={styles.sep} />
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="适应窗口"
              onPress={() => applyZoom({ ...stateRef.current, scale: 1, tx: 0, ty: 0 })}
              style={({ pressed }) => [
                styles.textBtn,
                zoomedOut ? styles.btnActive : null,
                pressed ? styles.btnPressed : null,
              ]}
            >
              <Text style={[styles.labelText, zoomedOut ? styles.labelActive : null]}>适应</Text>
            </Pressable>
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="顺时针旋转 90 度"
              onPress={() => applyZoom(rotateClockwise(stateRef.current, viewportRef.current, naturalRef.current, EDGE_INSET))}
              style={({ pressed }) => [styles.iconBtn, pressed ? styles.btnPressed : null]}
            >
              <RotateCw size={15} color="#F4F6FA" />
            </Pressable>
          </View>
        </View>
      ) : null}
    </View>
  )
}

const styles = StyleSheet.create({
  root: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    overflow: 'hidden',
  },
  stage: {
    overflow: 'hidden',
  },
  image: {
    width: '100%',
    height: '100%',
  },
  capsuleWrap: {
    position: 'absolute',
    left: 0,
    right: 0,
    alignItems: 'center',
  },
  capsule: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 2,
    paddingHorizontal: 6,
    paddingVertical: 4,
    borderRadius: 22,
    backgroundColor: 'rgba(20, 22, 26, 0.84)',
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.16)',
  },
  iconBtn: {
    width: 34,
    height: 34,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
  },
  pctBtn: {
    minWidth: 50,
    height: 34,
    paddingHorizontal: 6,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
  },
  textBtn: {
    height: 34,
    paddingHorizontal: 10,
    borderRadius: 17,
    alignItems: 'center',
    justifyContent: 'center',
  },
  btnPressed: {
    backgroundColor: 'rgba(255, 255, 255, 0.16)',
  },
  btnActive: {
    backgroundColor: 'rgba(255, 255, 255, 0.22)',
  },
  sep: {
    width: StyleSheet.hairlineWidth,
    height: 16,
    marginHorizontal: 3,
    backgroundColor: 'rgba(255, 255, 255, 0.2)',
  },
  pctText: {
    color: '#F4F6FA',
    fontSize: 12,
    fontWeight: '600',
    fontVariant: ['tabular-nums'],
  },
  labelText: {
    color: 'rgba(224, 228, 236, 0.78)',
    fontSize: 12,
    fontWeight: '600',
  },
  labelActive: {
    color: '#F4F6FA',
  },
  unsafeCard: {
    paddingHorizontal: 18,
    paddingVertical: 14,
    borderRadius: 14,
    backgroundColor: 'rgba(20, 22, 26, 0.86)',
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.16)',
    maxWidth: '86%',
  },
  unsafeText: {
    color: '#FCB966',
    fontSize: 12,
    textAlign: 'center',
  },
})
