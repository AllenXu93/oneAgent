import { isValidElement, memo, useContext, useMemo, type ReactNode } from 'react'
import { Alert, Linking, ScrollView, StyleSheet, Text, View, type TextStyle, type ViewStyle } from 'react-native'
import { Renderer, useMarkdown, type MarkedStyles } from 'react-native-marked'

import { SessionLinkContext, useFileLinks } from '@/lib/fileLinkContext'
import { externalWebLink, fileTargetAtLine } from '@/lib/fileLinks'
import { mono, useTheme } from '@/lib/theme'
import { CopyText } from './CopyText'

// onPress returns true when the app handled the link itself, such as opening a
// file preview; otherwise the renderer opens it the way every other link is.
type LinkHandler = (href: string) => boolean

// Only compact plain labels. Keep mixed inline content at the normal width.
function shortLabel(cell: ReactNode[]) {
  if (cell.length !== 1) return false
  const node = cell[0]
  const text = isValidElement<{ children?: ReactNode }>(node) ? node.props.children : node
  return typeof text === 'string' && text.length <= 4
}

class MessageRenderer extends Renderer {
  constructor(private readonly codeBackground: string, private readonly onPress: LinkHandler) {
    super()
  }

  // Marked calls text() for plain runs only, keeping literal code untouched.
  override text(text: string | ReactNode[], styles?: TextStyle): ReactNode {
    if (typeof text !== 'string' || !text.includes('://')) return super.text(text, styles)
    const parts = text.split(/(\b(?!https?:)[a-z][a-z0-9+.-]*:\/\/(?:threads?|sessions?|conversations?)[/?][a-z0-9_.~:/%?&=+#-]*[a-z0-9_~%=-])/gi)
    if (parts.length === 1) return super.text(text, styles)
    return super.text(parts.map((part, i) => i % 2
      ? this.link(part, part, { ...styles, textDecorationLine: 'underline' })
      : part), styles)
  }

  override image(_uri: string, alt?: string) {
    // Image bytes come from a session-scoped attachment request. A Markdown
    // URL from a legacy message must not open a local file or ping a remote host.
    return <Text key={this.getKey()}>{alt ? `［图片：${alt}］` : '［图片不可用］'}</Text>
  }

  override code(text: string, _language?: string, containerStyle?: ViewStyle, textStyle?: TextStyle) {
    return (
      <View key={this.getKey()} style={[layout.code, { backgroundColor: this.codeBackground }]}>
        <View style={layout.codeActions}>
          <CopyText text={text} label="复制代码" />
        </View>
        <ScrollView horizontal style={layout.horizontal} contentContainerStyle={[containerStyle, layout.horizontalContent]}>
          <View><Text selectable style={textStyle}>{text}</Text></View>
        </ScrollView>
      </View>
    )
  }

  override table(header: ReactNode[][], rows: ReactNode[][][], tableStyle?: ViewStyle, rowStyle?: ViewStyle, cellStyle?: ViewStyle) {
    // The default renderer sizes cells against the screen, even in a narrow
    // bubble. Share column sizes across rows and wrap within the bubble first.
    const allRows = [header, ...rows]
    const wide = header.length > 2
    const columns = header.map((_, i) => {
      const weight = allRows.every(row => shortLabel(row[i])) ? 1 : 2
      return wide ? { width: 88 * weight } : { flexBasis: 88 * weight, flexGrow: weight, flexShrink: 1 }
    })
    const table = (
      <View key={this.getKey()} style={tableStyle}>
        {allRows.map((row, r) => (
          <View key={r} style={[rowStyle, r > 0 && layout.rowDivider]}>
            {row.map((cell, i) => (
              <View key={i} style={[cellStyle, columns[i], i > 0 && layout.cellDivider]}>
                <Text selectable style={r === 0 && layout.header}>{cell}</Text>
              </View>
            ))}
          </View>
        ))}
      </View>
    )
    if (!wide) return table
    return (
      <ScrollView key={this.getKey()} horizontal style={layout.horizontal} contentContainerStyle={layout.horizontalContent}>
        {table}
      </ScrollView>
    )
  }

  override heading(text: string | ReactNode[], style?: TextStyle) {
    return <Text key={this.getKey()} selectable accessibilityRole="header" style={style}>{text}</Text>
  }

  override link(children: string | ReactNode[], href: string, styles?: TextStyle, title?: string) {
    return (
      <Text
        key={this.getKey()}
        selectable
        accessibilityRole="link"
        accessibilityHint={title || '打开链接'}
        onPress={() => {
          if (this.onPress(href)) return
          const url = externalWebLink(href)
          if (!url) {
            Alert.alert('无法打开链接', '仅支持网页地址和当前会话内可预览的文件。')
            return
          }
          Linking.openURL(url).catch(() => Alert.alert('无法打开网页'))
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
  const { c, scheme, display: { size } } = useTheme()
  const fileLinks = useFileLinks()
  const openSession = useContext(SessionLinkContext)

  const styles = useMemo<MarkedStyles>(
    () => ({
      text: { fontSize: size, lineHeight: Math.round(size * 1.5), color: c.text },
      paragraph: { marginTop: 0, marginBottom: 10 },
      strong: { fontWeight: '600' },
      em: { fontStyle: 'italic' },
      link: { color: c.accent, textDecorationLine: 'underline' },
      h1: { fontSize: 22, lineHeight: 29, fontWeight: '700', marginTop: 12, marginBottom: 6, color: c.text },
      h2: { fontSize: 20, lineHeight: 27, fontWeight: '700', marginTop: 10, marginBottom: 6, color: c.text },
      h3: { fontSize: 18, lineHeight: 26, fontWeight: '600', marginTop: 8, marginBottom: 4, color: c.text },
      h4: { fontSize: size, lineHeight: Math.round(size * 1.5), fontWeight: '600', marginTop: 8, marginBottom: 4, color: c.text },
      h5: { fontSize: size, lineHeight: Math.round(size * 1.5), fontWeight: '600', color: c.text },
      h6: { fontSize: size, lineHeight: Math.round(size * 1.5), fontWeight: '600', color: c.muted },
      blockquote: {
        borderLeftWidth: 3,
        borderLeftColor: c.border,
        paddingLeft: 12,
        marginVertical: 8,
      },
      list: { marginVertical: 6 },
      li: { fontSize: size, lineHeight: Math.round(size * 1.5), color: c.text },
      code: {
        paddingHorizontal: 12,
        paddingBottom: 12,
      },
      codeText: { fontFamily: mono, fontSize: size - 2, lineHeight: size + 6, color: c.text },
      codespan: {
        fontFamily: mono,
        fontSize: size - 2,
        color: c.text,
        backgroundColor: c.bubble,
      },
      hr: { backgroundColor: c.border, height: 1, marginVertical: 10 },
      table: { borderColor: c.border, borderWidth: 1, borderRadius: 6, marginVertical: 6 },
      tableRow: { borderColor: c.border },
      tableCell: { padding: 6, borderColor: c.border },
    }),
    [c, size],
  )
  const theme = useMemo(
    () => ({ colors: { text: c.text, code: c.bubble, link: c.accent, border: c.border } }),
    [c],
  )
  // Marked allocates incrementing keys on the renderer. Start over for
  // each parse so appending a token keeps preceding native views mounted.
  const parsed = useMemo(() => ({
    value, renderer: new MessageRenderer(c.bubble, href => {
      if (openSession && /^(?!https?:)[a-z][a-z0-9+.-]*:\/\/(?:threads?|sessions?|conversations?)[/?]/i.test(href)) {
        openSession(href)
        return true
      }
      if (!fileLinks?.cwd) return false
      const target = fileTargetAtLine(href, fileLinks.cwd)
      if (!target) return false
      fileLinks.open(target)
      return true
    }),
  }), [c.bubble, fileLinks, openSession, value])

  const elements = useMarkdown(parsed.value, { colorScheme: scheme, theme, styles, renderer: parsed.renderer })

  return <View style={{ flexShrink: 1 }}>{elements}</View>
}

export const MarkdownView = memo(MarkdownViewBase)

const layout = StyleSheet.create({
  horizontal: { flexGrow: 0, flexShrink: 0, maxWidth: '100%' },
  horizontalContent: { alignItems: 'flex-start' },
  rowDivider: { borderTopWidth: StyleSheet.hairlineWidth },
  cellDivider: { borderLeftWidth: StyleSheet.hairlineWidth },
  header: { fontWeight: '600' },
  code: { borderRadius: 10, marginVertical: 8, overflow: 'hidden' },
  codeActions: { alignItems: 'flex-end', paddingHorizontal: 4 },
})
