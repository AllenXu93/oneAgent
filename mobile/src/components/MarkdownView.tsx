import { memo, useMemo, type ReactNode } from 'react'
import { Linking, Text, useColorScheme, View, type TextStyle, type ViewStyle } from 'react-native'
import { Renderer, useMarkdown, type MarkedStyles } from 'react-native-marked'

import { useFileLinks } from '@/lib/fileLinkContext'
import { fileTargetAtLine } from '@/lib/fileLinks'
import { mono, useTheme } from '@/lib/theme'
import { CopyText } from './CopyText'

// onPress returns true when the app handled the link itself, such as opening a
// file preview; otherwise the renderer opens it the way every other link is.
type LinkHandler = (href: string) => boolean

class MessageRenderer extends Renderer {
  private readonly onPress?: LinkHandler

  constructor(onPress?: LinkHandler) {
    super()
    this.onPress = onPress
  }

  override image(_uri: string, alt?: string) {
    // Image bytes come from a session-scoped attachment request. A Markdown
    // URL from a legacy message must not open a local file or ping a remote host.
    return <Text key={this.getKey()}>{alt ? `［图片：${alt}］` : '［图片不可用］'}</Text>
  }

  override code(text: string, language?: string, containerStyle?: ViewStyle, textStyle?: TextStyle) {
    return (
      <View key={this.getKey()}>
        <CopyText text={text} label="复制代码" />
        {super.code(text, language, containerStyle, textStyle)}
      </View>
    )
  }

  override link(children: string | ReactNode[], href: string, styles?: TextStyle, title?: string) {
    return (
      <Text
        key={this.getKey()}
        selectable
        accessibilityRole="link"
        accessibilityHint="打开链接"
        accessibilityLabel={title || '链接'}
        onPress={() => {
          if (this.onPress?.(href)) return
          Linking.openURL(href).catch(() => {
            console.warn("URL can't be opened", href)
          })
        }}
        style={styles}
      >
        {children}
      </Text>
    )
  }
}

// Agent output is untrusted text. The RN renderer builds native Text nodes
// instead of HTML, so there is no injection path to sanitize, and only the
// markdown the desktop shows is rendered.
//
// The theme and the style table are memoized on the palette: react-native-marked
// keys its parser on their identities, so a fresh object on every render would
// re-lex and re-parse the whole message while a turn streams.
function MarkdownViewBase({ value }: { value: string }) {
  const { c } = useTheme()
  const fileLinks = useFileLinks()
  const scheme = useColorScheme() === 'dark' ? 'dark' : 'light'

  const styles = useMemo<MarkedStyles>(
    () => ({
      text: { fontSize: 15, lineHeight: 22, color: c.text },
      paragraph: { marginTop: 0, marginBottom: 8 },
      strong: { fontWeight: '600' },
      em: { fontStyle: 'italic' },
      link: { color: c.text, textDecorationLine: 'underline' },
      h1: { fontSize: 21, lineHeight: 27, fontWeight: '700', marginTop: 8, marginBottom: 6, color: c.text },
      h2: { fontSize: 19, lineHeight: 25, fontWeight: '700', marginTop: 8, marginBottom: 6, color: c.text },
      h3: { fontSize: 17, lineHeight: 23, fontWeight: '600', marginTop: 6, marginBottom: 4, color: c.text },
      h4: { fontSize: 16, lineHeight: 22, fontWeight: '600', marginTop: 6, marginBottom: 4, color: c.text },
      h5: { fontSize: 15, lineHeight: 21, fontWeight: '600', color: c.text },
      h6: { fontSize: 15, lineHeight: 21, fontWeight: '600', color: c.muted },
      blockquote: {
        borderLeftWidth: 3,
        borderLeftColor: c.border,
        paddingLeft: 10,
        marginVertical: 6,
      },
      list: { marginVertical: 4 },
      li: { fontSize: 15, lineHeight: 22, color: c.text },
      code: {
        backgroundColor: c.bubble,
        borderRadius: 8,
        padding: 10,
        marginVertical: 6,
      },
      codeText: { fontFamily: mono, fontSize: 12.5, lineHeight: 18, color: c.text },
      codespan: {
        fontFamily: mono,
        fontSize: 13,
        color: c.text,
        backgroundColor: c.bubble,
      },
      hr: { backgroundColor: c.border, height: 1, marginVertical: 10 },
      table: { borderColor: c.border, borderWidth: 1, borderRadius: 6, marginVertical: 6 },
      tableRow: { borderColor: c.border },
      tableCell: { padding: 6 },
    }),
    [c],
  )
  const theme = useMemo(
    () => ({ colors: { text: c.text, code: c.bubble, link: c.text, border: c.border } }),
    [c],
  )
  const renderer = useMemo(
    () => new MessageRenderer(href => {
      if (!fileLinks) return false
      const target = fileTargetAtLine(href, fileLinks.cwd)
      if (!target) return false
      fileLinks.open(target)
      return true
    }),
    [fileLinks],
  )

  const elements = useMarkdown(value, { colorScheme: scheme, theme, styles, renderer })

  return <View style={{ flexShrink: 1 }}>{elements}</View>
}

export const MarkdownView = memo(MarkdownViewBase)
