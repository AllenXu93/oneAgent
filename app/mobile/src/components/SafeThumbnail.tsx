import { useEffect, useMemo, useState } from 'react'
import { Image, Platform, StyleSheet, Text, View, type ImageResizeMode, type ImageStyle, type StyleProp } from 'react-native'

import {
  dataUriImageInfo,
  exceedsNativeDecodeBudget,
  isAnimatedImageUri,
  type Size,
} from '@/lib/imageZoom'

// Reserve the same space before and after the gateway confirms a message.
export const messageThumbnailSize = { width: 148, height: 98 } as const

export interface SafeThumbnailProps {
  uri: string
  fileName?: string
  knownSize?: Size
  accessibilityLabel?: string
  resizeMode?: ImageResizeMode
  style?: StyleProp<ImageStyle>
}

/**
 * Renders a thumbnail image while preventing Android Fresco's animated decoders
 * (GIF / animated WebP) from allocating full-resolution frame bitmaps for
 * oversized images before the lightbox is even opened.
 */
export function SafeThumbnail({
  uri,
  fileName,
  knownSize,
  accessibilityLabel,
  resizeMode,
  style,
}: SafeThumbnailProps) {
  const android = Platform.OS === 'android'
  const isDataUri = /^data:/i.test(uri)
  const dataUriInfo = useMemo(
    () => (android && isDataUri ? dataUriImageInfo(uri) : undefined),
    [android, isDataUri, uri],
  )
  const initialSize = useMemo<Size | undefined>(() => {
    if (dataUriInfo) return { width: dataUriInfo.width, height: dataUriInfo.height }
    if (knownSize && knownSize.width > 0 && knownSize.height > 0) return knownSize
    return undefined
  }, [dataUriInfo, knownSize])

  const animatedCandidate = android && (
    dataUriInfo ? dataUriInfo.animated : isAnimatedImageUri(uri, fileName)
  )
  const needsProbe = animatedCandidate && !initialSize && !isDataUri
  const [probeState, setProbeState] = useState<{ uri: string; size?: Size; failed?: boolean }>()

  useEffect(() => {
    if (!needsProbe) return
    let active = true
    void Image.getSize(uri).then(size => {
      if (active) {
        setProbeState(size.width > 0 && size.height > 0 ? { uri, size } : { uri, failed: true })
      }
    }, () => {
      if (active) setProbeState({ uri, failed: true })
    })
    return () => { active = false }
  }, [needsProbe, uri])

  if (!android) {
    return (
      <Image
        source={{ uri }}
        accessibilityLabel={accessibilityLabel}
        resizeMode={resizeMode}
        style={style}
      />
    )
  }

  const resolvedSize = initialSize ?? (probeState?.uri === uri ? probeState.size : undefined)
  const probeFailed = animatedCandidate && !resolvedSize && (
    (isDataUri && !dataUriInfo)
    || (probeState?.uri === uri && probeState.failed === true)
  )
  const unsafeAnimated = animatedCandidate && (probeFailed || exceedsNativeDecodeBudget(resolvedSize))
  const waitingProbe = needsProbe && probeState?.uri !== uri

  if (unsafeAnimated) {
    return (
      <View accessibilityLabel={accessibilityLabel} style={[style, styles.placeholder]}>
        <Text numberOfLines={1} style={styles.badge}>动图</Text>
      </View>
    )
  }

  if (waitingProbe) {
    return <View accessibilityLabel={accessibilityLabel} style={[style, styles.placeholder]} />
  }

  return (
    <Image
      source={{ uri }}
      accessibilityLabel={accessibilityLabel}
      resizeMode={resizeMode}
      resizeMethod="resize"
      style={style}
    />
  )
}

const styles = StyleSheet.create({
  placeholder: {
    alignItems: 'center',
    justifyContent: 'center',
    backgroundColor: 'rgba(128, 134, 148, 0.16)',
  },
  badge: {
    fontSize: 11,
    fontWeight: '600',
    color: 'rgba(128, 134, 148, 0.92)',
  },
})
