import { useEffect, useState } from 'react'
import { ActivityIndicator, Image, ScrollView, StyleSheet, Text, View } from 'react-native'

import { api, errorMessage, type Ref, type SessionFile } from '@/lib/api'
import type { FileTarget } from '@/lib/fileLinks'
import { mono, useTheme } from '@/lib/theme'
import { Sheet } from './Sheet'

interface FilePreviewProps {
  visible: boolean
  gateway: string
  token: string
  session: Ref
  target: FileTarget | null
  onClose: () => void
}

// FilePreview reads one file from the session's machine. It is read-only:
// the phone shows the bytes and never offers an editor or a save action.
export function FilePreview({ visible, gateway, token, session, target, onClose }: FilePreviewProps) {
  return (
    <Sheet visible={visible} onClose={onClose} title="文件预览">
      {target ? (
        <FilePreviewBody
          key={`${target.path}:${target.line}`}
          gateway={gateway}
          token={token}
          session={session}
          target={target}
        />
      ) : null}
    </Sheet>
  )
}

interface PreviewState {
  loading: boolean
  file: SessionFile | null
  error: string
}

// The body is keyed by path, so opening another file starts from a fresh
// loading state without writing state during an effect.
function FilePreviewBody({
  gateway,
  token,
  session,
  target,
}: {
  gateway: string
  token: string
  session: Ref
  target: FileTarget
}) {
  const { c } = useTheme()
  const [state, setState] = useState<PreviewState>({ loading: true, file: null, error: '' })

  useEffect(() => {
    let alive = true
    api.file(gateway, token, session, target.path).then(file => {
      if (alive) setState({ loading: false, file, error: '' })
    }).catch(caught => {
      if (alive) setState({ loading: false, file: null, error: errorMessage(caught) })
    })
    return () => { alive = false }
  }, [gateway, token, session, target.path])

  const { loading, file, error } = state
  return (
    <View style={styles.body}>
      <Text style={[styles.path, { color: c.text }]} numberOfLines={2}>{target.path}</Text>
      {target.line ? (
        <Text style={[styles.detail, { color: c.muted }]}>第 {target.line} 行</Text>
      ) : null}
      {loading ? (
        <ActivityIndicator style={{ marginVertical: 28 }} color={c.muted} />
      ) : error ? (
        <Text style={[styles.error, { color: c.danger }]}>{error}</Text>
      ) : file?.kind === 'image' && file.data ? (
        <View style={[styles.imageBox, { backgroundColor: c.sidebar, borderColor: c.border }]}>
          <Image
            source={{ uri: `data:${file.mime ?? 'image/png'};base64,${file.data}` }}
            resizeMode="contain"
            style={styles.image}
            accessibilityLabel={target.path}
          />
        </View>
      ) : (
        <ScrollView style={styles.textScroll} nestedScrollEnabled>
          <Text selectable style={[styles.code, { color: c.text }]}>
            {file?.content ?? ''}
          </Text>
        </ScrollView>
      )}
      {file?.truncated ? (
        <Text style={[styles.detail, { color: c.muted }]}>文件较大，只显示前面的内容。</Text>
      ) : null}
      {file ? (
        <Text style={[styles.detail, { color: c.muted }]}>只读预览 · {file.size.toLocaleString()} 字节</Text>
      ) : null}
    </View>
  )
}

const styles = StyleSheet.create({
  body: {
    paddingHorizontal: 16,
    paddingBottom: 8,
    gap: 6,
  },
  path: {
    fontSize: 14,
    fontWeight: '600',
  },
  detail: {
    fontSize: 11.5,
  },
  error: {
    fontSize: 13,
    lineHeight: 19,
    paddingVertical: 12,
  },
  imageBox: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: 8,
    overflow: 'hidden',
    marginTop: 4,
  },
  image: {
    width: '100%',
    height: 320,
  },
  textScroll: {
    maxHeight: 420,
    marginTop: 4,
  },
  code: {
    fontFamily: mono,
    fontSize: 12.5,
    lineHeight: 18,
    paddingVertical: 4,
  },
})
