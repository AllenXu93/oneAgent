import { useRef, useState } from 'react'
import { ActivityIndicator, Pressable, ScrollView, StyleSheet, View } from 'react-native'
import { ImagePlus, X } from 'lucide-react-native'

import { errorMessage } from '@/lib/api'
import { pickImages, type DraftImage } from '@/lib/imageDrafts'
import { maxDraftImages } from '@/lib/results'
import { useTheme } from '@/lib/theme'
import { ImageLightbox } from './ImageLightbox'
import { messageThumbnailSize, SafeThumbnail } from './SafeThumbnail'

export function AddImages({ images, disabled, onChange, onError }: {
  images: DraftImage[]
  disabled: boolean
  onChange: (images: DraftImage[]) => void
  onError: (error: string) => void
}) {
  const { c } = useTheme()
  const picking = useRef(false)
  const [busy, setBusy] = useState(false)
  const unavailable = busy || disabled || images.length >= maxDraftImages

  async function add() {
    if (unavailable || picking.current) return
    picking.current = true
    setBusy(true)
    try {
      const added = await pickImages(maxDraftImages - images.length)
      if (added.length) onChange(added)
    } catch (error) {
      onError(errorMessage(error))
    } finally {
      picking.current = false
      setBusy(false)
    }
  }

  return (
    <Pressable onPress={() => void add()} disabled={unavailable} accessibilityRole="button"
      accessibilityLabel="添加图片" accessibilityState={{ disabled: unavailable, busy }} style={[styles.add, { backgroundColor: c.sidebar, opacity: unavailable ? 0.6 : 1 }]}>
      {busy ? <ActivityIndicator size="small" color={c.muted} /> : <ImagePlus size={18} color={c.text} strokeWidth={1.7} />}
    </Pressable>
  )
}

export function DraftImages({ images, onRemove, inMessage = false }: {
  inMessage?: boolean
  images: DraftImage[]
  onRemove?: (index: number) => void
}) {
  const { c } = useTheme()
  const [previewIndex, setPreviewIndex] = useState<number | null>(null)
  if (!images.length) return null
  const activeIndex = previewIndex !== null && previewIndex < images.length ? previewIndex : null
  const active = activeIndex !== null ? images[activeIndex] : undefined
  const items = images.map((image, index) => (
    <View key={`${index}:${image.uri}`} style={[styles.frame, inMessage && messageThumbnailSize, { backgroundColor: c.sidebar }]}>
      <Pressable
        accessibilityRole="button"
        accessibilityLabel={image.fileName ? `预览 ${image.fileName}` : `预览图片 ${index + 1}`}
        onPress={() => setPreviewIndex(index)}
        style={inMessage ? messageThumbnailSize : styles.thumb}
      >
        <SafeThumbnail
          uri={image.uri}
          fileName={image.fileName ?? undefined}
          knownSize={image.width && image.height ? { width: image.width, height: image.height } : undefined}
          accessibilityLabel={image.fileName ?? `图片 ${index + 1}`}
          resizeMode={inMessage ? 'contain' : 'cover'}
          style={styles.image}
        />
      </Pressable>
      {onRemove ? (
        <Pressable accessibilityRole="button" accessibilityLabel={`移除图片 ${index + 1}`}
          onPress={() => {
            if (previewIndex === index) setPreviewIndex(null)
            else if (previewIndex !== null && previewIndex > index) setPreviewIndex(previewIndex - 1)
            onRemove(index)
          }} style={styles.close}>
          <X size={17} color={c.text} />
        </Pressable>
      ) : null}
    </View>
  ))
  return (
    <>
      {inMessage ? (
        <View style={styles.attachments}>{items}</View>
      ) : (
        <ScrollView horizontal keyboardShouldPersistTaps="handled" style={styles.strip} contentContainerStyle={styles.list}>
          {items}
        </ScrollView>
      )}
      {active && activeIndex !== null ? (
        <ImageLightbox
          title={active.fileName ?? `图片 ${activeIndex + 1}`}
          uri={active.uri}
          resetKey={`${activeIndex}:${active.uri}`}
          index={activeIndex}
          total={images.length}
          onPrev={activeIndex > 0 ? () => setPreviewIndex(activeIndex - 1) : undefined}
          onNext={activeIndex < images.length - 1 ? () => setPreviewIndex(activeIndex + 1) : undefined}
          onClose={() => setPreviewIndex(null)}
        />
      ) : null}
    </>
  )
}

const styles = StyleSheet.create({
  add: { width: 44, height: 44, borderRadius: 22, alignItems: 'center', justifyContent: 'center' },
  attachments: { alignItems: 'flex-start', gap: 5 },
  strip: { height: 62, flexGrow: 0, flexShrink: 0 },
  list: { alignItems: 'flex-start', gap: 7, paddingTop: 4, paddingRight: 5 },
  frame: { height: 58, flexDirection: 'row', alignItems: 'center', borderRadius: 10 },
  thumb: { width: 58, height: 58 },
  image: { width: '100%', height: '100%', borderRadius: 8 },
  close: { width: 44, height: 58, alignItems: 'center', justifyContent: 'center' },
})
