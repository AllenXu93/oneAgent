import { useEffect, useState } from 'react'
import { ActivityIndicator, Modal, Platform, Pressable, StyleSheet, Text, View } from 'react-native'
import { ChevronLeft, ChevronRight, X } from 'lucide-react-native'
import { useSafeAreaInsets } from 'react-native-safe-area-context'

import { useTheme } from '@/lib/theme'
import type { Size } from '@/lib/imageZoom'
import { ZoomableImage } from './ZoomableImage'

export interface ImageLightboxProps {
  visible?: boolean
  title: string
  uri?: string
  resetKey?: string
  loading?: boolean
  statusText?: string
  errorText?: string
  onRetry?: () => void
  index?: number
  total?: number
  onPrev?: () => void
  onNext?: () => void
  onBack?: () => void
  onClose: () => void
}

/**
 * Codex-style frameless dark lightbox shared across mobile result images,
 * inline message pictures, and draft attachments.
 */
export function ImageLightbox({
  visible = true,
  title,
  uri,
  resetKey,
  loading = false,
  statusText,
  errorText,
  onRetry,
  index = 0,
  total = 1,
  onPrev,
  onNext,
  onBack,
  onClose,
}: ImageLightboxProps) {
  const { reduceMotion } = useTheme()
  const insets = useSafeAreaInsets()
  const [hudVisible, setHudVisible] = useState(true)
  const [naturalState, setNaturalState] = useState<{ uri?: string; size: Size }>({
    uri,
    size: { width: 0, height: 0 },
  })
  const natural = naturalState.uri === uri ? naturalState.size : { width: 0, height: 0 }

  useEffect(() => {
    if (Platform.OS !== 'web' || !visible || typeof window === 'undefined') return
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault()
        ;(onBack ?? onClose)()
      } else if (event.key === 'ArrowLeft' && total > 1 && index > 0 && onPrev) {
        event.preventDefault()
        onPrev()
      } else if (event.key === 'ArrowRight' && total > 1 && index < total - 1 && onNext) {
        event.preventDefault()
        onNext()
      }
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [visible, total, index, onPrev, onNext, onBack, onClose])

  const dims = natural.width > 0 && natural.height > 0 ? `${Math.round(natural.width)} × ${Math.round(natural.height)}` : ''
  const metaParts = [dims, total > 1 ? `${index + 1} / ${total}` : '', statusText].filter(Boolean).join(' · ')
  const topOffset = Math.max(insets.top + 8, 16)
  const bottomOffset = Math.max(insets.bottom + 14, 18)

  return (
    <Modal visible={visible} transparent animationType={reduceMotion ? 'none' : 'fade'} onRequestClose={onBack ?? onClose}>
      <View style={styles.backdrop}>
        {uri ? (
          <ZoomableImage
            uri={uri}
            fileName={title}
            resetKey={resetKey}
            darkSurface
            showControls={hudVisible}
            keyboardEnabled={visible}
            controlsBottom={bottomOffset}
            onNaturalSize={size => setNaturalState({ uri, size })}
            onTapImage={() => setHudVisible(v => !v)}
            onTapBackdrop={() => {
              if (Platform.OS === 'web') onClose()
              else setHudVisible(v => !v)
            }}
          />
        ) : (
          <Pressable style={styles.emptyStage} onPress={onClose}>
            <Pressable style={styles.stateCard} onPress={e => e.stopPropagation()}>
              {loading ? (
                <View style={styles.loadingRow}>
                  <ActivityIndicator color="#F4F6FA" />
                  <Text style={styles.stateText}>正在读取图片…</Text>
                </View>
              ) : (
                <>
                  <Text style={styles.errorText}>{errorText || '图片暂不可预览'}</Text>
                  {onRetry ? (
                    <Pressable accessibilityRole="button" onPress={onRetry} style={styles.retryBtn}>
                      <Text style={styles.retryText}>重试</Text>
                    </Pressable>
                  ) : null}
                </>
              )}
            </Pressable>
          </Pressable>
        )}

        {hudVisible ? (
          <View style={[styles.topBar, { top: topOffset }]} pointerEvents="box-none">
            <View style={styles.topLeft} pointerEvents="box-none">
              {onBack ? (
                <Pressable
                  accessibilityRole="button"
                  accessibilityLabel="返回"
                  onPress={onBack}
                  style={({ pressed }) => [styles.circleBtn, pressed ? styles.btnPressed : null]}
                >
                  <ChevronLeft size={20} color="#F4F6FA" />
                </Pressable>
              ) : null}
              <View style={styles.titlePill}>
                <Text numberOfLines={1} style={styles.titleText}>{title || '原图'}</Text>
                {metaParts ? <Text numberOfLines={1} style={styles.metaText}>{metaParts}</Text> : null}
              </View>
            </View>
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="关闭图片预览"
              onPress={onClose}
              style={({ pressed }) => [styles.circleBtn, pressed ? styles.btnPressed : null]}
            >
              <X size={18} color="#F4F6FA" />
            </Pressable>
          </View>
        ) : null}

        {uri && errorText && hudVisible ? (
          <View style={[styles.errorBannerWrap, { top: topOffset + 48 }]} pointerEvents="box-none">
            <View style={styles.errorBanner}>
              <Text style={styles.errorText}>{errorText}</Text>
              {onRetry ? (
                <Pressable accessibilityRole="button" onPress={onRetry} style={styles.retryBtn}>
                  <Text style={styles.retryText}>重试</Text>
                </Pressable>
              ) : null}
            </View>
          </View>
        ) : null}

        {total > 1 && hudVisible ? (
          <>
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="上一张"
              disabled={index <= 0}
              onPress={onPrev}
              style={({ pressed }) => [
                styles.navBtn,
                styles.navLeft,
                pressed && index > 0 ? styles.btnPressed : null,
              ]}
            >
              <ChevronLeft size={22} color={index <= 0 ? 'rgba(255,255,255,0.28)' : '#F4F6FA'} />
            </Pressable>
            <Pressable
              accessibilityRole="button"
              accessibilityLabel="下一张"
              disabled={index >= total - 1}
              onPress={onNext}
              style={({ pressed }) => [
                styles.navBtn,
                styles.navRight,
                pressed && index < total - 1 ? styles.btnPressed : null,
              ]}
            >
              <ChevronRight size={22} color={index >= total - 1 ? 'rgba(255,255,255,0.28)' : '#F4F6FA'} />
            </Pressable>
          </>
        ) : null}
      </View>
    </Modal>
  )
}

const styles = StyleSheet.create({
  backdrop: {
    flex: 1,
    backgroundColor: Platform.OS === 'web' ? 'rgba(0, 0, 0, 0.78)' : 'rgba(0, 0, 0, 0.94)',
  },
  emptyStage: {
    flex: 1,
    alignItems: 'center',
    justifyContent: 'center',
    padding: 24,
  },
  stateCard: {
    paddingHorizontal: 18,
    paddingVertical: 14,
    borderRadius: 14,
    backgroundColor: 'rgba(20, 22, 26, 0.86)',
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.16)',
    alignItems: 'center',
    gap: 10,
  },
  loadingRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
  },
  stateText: {
    color: '#F4F6FA',
    fontSize: 13,
  },
  errorText: {
    color: '#FCB966',
    fontSize: 12,
    textAlign: 'center',
  },
  retryBtn: {
    paddingHorizontal: 12,
    paddingVertical: 6,
    borderRadius: 12,
    backgroundColor: 'rgba(255, 255, 255, 0.14)',
  },
  retryText: {
    color: '#F4F6FA',
    fontSize: 12,
    fontWeight: '600',
  },
  topBar: {
    position: 'absolute',
    left: 14,
    right: 14,
    flexDirection: 'row',
    alignItems: 'center',
    justifyContent: 'space-between',
    gap: 10,
  },
  topLeft: {
    flex: 1,
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    minWidth: 0,
  },
  titlePill: {
    flexShrink: 1,
    paddingHorizontal: 12,
    paddingVertical: 7,
    borderRadius: 18,
    backgroundColor: 'rgba(20, 22, 26, 0.82)',
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.16)',
    gap: 2,
  },
  titleText: {
    color: '#F4F6FA',
    fontSize: 13,
    fontWeight: '600',
  },
  metaText: {
    color: 'rgba(220, 225, 235, 0.74)',
    fontSize: 11,
  },
  circleBtn: {
    width: 44,
    height: 44,
    borderRadius: 22,
    alignItems: 'center',
    justifyContent: 'center',
    backgroundColor: 'rgba(24, 26, 30, 0.86)',
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.18)',
  },
  btnPressed: {
    backgroundColor: 'rgba(54, 58, 68, 0.94)',
  },
  errorBannerWrap: {
    position: 'absolute',
    left: 16,
    right: 16,
    alignItems: 'center',
  },
  errorBanner: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 10,
    paddingHorizontal: 12,
    paddingVertical: 7,
    borderRadius: 14,
    backgroundColor: 'rgba(20, 22, 26, 0.86)',
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.16)',
  },
  navBtn: {
    position: 'absolute',
    top: '50%',
    marginTop: -22,
    width: 44,
    height: 44,
    borderRadius: 22,
    alignItems: 'center',
    justifyContent: 'center',
    backgroundColor: 'rgba(20, 22, 26, 0.78)',
    borderWidth: StyleSheet.hairlineWidth,
    borderColor: 'rgba(255, 255, 255, 0.16)',
  },
  navLeft: {
    left: 14,
  },
  navRight: {
    right: 14,
  },
})
