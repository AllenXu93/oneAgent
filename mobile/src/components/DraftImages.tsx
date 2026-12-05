import { useRef, useState } from 'react'
import { ActivityIndicator, Image, Pressable, ScrollView, StyleSheet, View } from 'react-native'
import { ImagePlus, X } from 'lucide-react-native'

import { errorMessage } from '@/lib/api'
import { pickImages, type DraftImage } from '@/lib/imageDrafts'
import { maxDraftImages } from '@/lib/results'
import { useTheme } from '@/lib/theme'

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
    <Pressable onPress={() => void add()} disabled={unavailable} hitSlop={4} accessibilityRole="button"
      accessibilityLabel="添加图片" style={[styles.add, { backgroundColor: c.sidebar, opacity: unavailable ? 0.6 : 1 }]}>
      {busy ? <ActivityIndicator size="small" color={c.muted} /> : <ImagePlus size={18} color={c.text} strokeWidth={1.7} />}
    </Pressable>
  )
}

export function DraftImages({ images, onRemove }: {
  images: DraftImage[]
  onRemove?: (index: number) => void
}) {
  const { c } = useTheme()
  if (!images.length) return null
  return (
    <ScrollView horizontal keyboardShouldPersistTaps="handled" contentContainerStyle={styles.list}>
      {images.map((image, index) => (
        <View key={`${index}:${image.uri}`} style={styles.frame}>
          <Image source={{ uri: image.uri }} accessibilityLabel={image.fileName ?? `图片 ${index + 1}`} style={styles.image} />
          {onRemove ? (
            <Pressable accessibilityRole="button" accessibilityLabel={`移除图片 ${index + 1}`}
              onPress={() => onRemove(index)} hitSlop={14} style={[styles.close, { backgroundColor: c.canvas }]}>
              <X size={13} color={c.text} />
            </Pressable>
          ) : null}
        </View>
      ))}
    </ScrollView>
  )
}

const styles = StyleSheet.create({
  add: { width: 36, height: 36, borderRadius: 18, alignItems: 'center', justifyContent: 'center', marginBottom: 2 },
  list: { gap: 7, paddingTop: 4, paddingRight: 5 },
  frame: { width: 58, height: 58 },
  image: { width: '100%', height: '100%', borderRadius: 8 },
  close: { position: 'absolute', right: 0, top: 0, padding: 2, borderRadius: 10 },
})
