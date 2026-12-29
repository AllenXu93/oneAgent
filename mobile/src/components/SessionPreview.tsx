import { useEffect, useState } from 'react'
import { ActivityIndicator, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native'
import { ArrowRight, RefreshCw } from 'lucide-react-native'

import { api, ApiError, type Session, type TranscriptEvent } from '@/lib/api'
import { useAuth } from '@/lib/auth'
import { relative, sessionLocation, statusLabel, statusTone, title } from '@/lib/format'
import { useTheme } from '@/lib/theme'
import { Sheet } from './Sheet'
import { toneColor } from './StatusDot'

// Only the selected session is fetched. Previews neither subscribe nor mark read.
export function previewMessages(events: TranscriptEvent[]) {
  const messages: { role: string; text: string }[] = []
  for (let i = events.length - 1; i >= 0 && messages.length < 3; i--) {
    const event = events[i]
    if (event.type !== 'user' && event.type !== 'assistant') continue
    const value = event.parts?.length
      ? event.parts.map(part => part.type === 'image' ? '〔图片〕' : part.text).join('')
      : event.text
    const text = value?.trim()
    if (text) messages.unshift({ role: event.type, text: text.length > 800 ? text.slice(0, 800) + '…' : text })
  }
  return messages
}

export function SessionPreview({ session, onOpen, onClose }: {
  session: Session; onOpen: () => void; onClose: () => void
}) {
  const { c } = useTheme()
  const { gateway, token, isCurrentConnection, signOut } = useAuth()
  const { machine, engine, native_id } = session
  const heading = session.is_worktree && (!session.title?.trim() || session.title.trim() === session.cwd)
    ? '未命名会话' : title(session)
  const [version, setVersion] = useState(0)
  const [messages, setMessages] = useState<ReturnType<typeof previewMessages>>()
  const [error, setError] = useState('')

  useEffect(() => {
    if (!isCurrentConnection()) return
    const request = new AbortController()
    const current = () => !request.signal.aborted && isCurrentConnection()
    void api.events(gateway, token, { machine, engine, native_id }, 'chat', 8, {}, request.signal)
      .then(page => {
        if (current()) setMessages(previewMessages(page.events ?? []))
      })
      .catch(reason => {
        if (!current()) return
        if (reason instanceof ApiError && reason.status === 401) void signOut()
        setError(reason instanceof ApiError && [403, 404].includes(reason.status)
          ? '会话不存在或已无权访问。' : '暂时无法读取最近消息，请重试。')
      })
    return () => request.abort()
  }, [gateway, token, machine, engine, native_id, version, isCurrentConnection, signOut])

  return (
    <Sheet visible title="会话预览" onClose={onClose}>
      <ScrollView style={{ flexShrink: 1 }} contentContainerStyle={styles.content}>
        <Text style={{ color: c.text, fontSize: 20, lineHeight: 28, fontWeight: '600' }}>{heading}</Text>
        <Text style={[styles.meta, { color: c.muted }]}>
          {[sessionLocation(session), machine, session.model || engine].filter(Boolean).join(' · ')}
        </Text>
        <View style={[styles.info, { borderColor: c.border }]}>
          <Text style={{ color: toneColor(c, statusTone(session)), fontSize: 13, fontWeight: '600' }}>{statusLabel(session)}</Text>
          <Text style={[styles.meta, { color: c.muted }]}>{relative(session.updated_at)}</Text>
          <Pressable onPress={() => { setMessages(undefined); setError(''); setVersion(v => v + 1) }} accessibilityRole="button" accessibilityLabel="刷新预览"
            style={styles.refresh}>
            <RefreshCw size={16} color={c.muted} />
          </Pressable>
        </View>
        {error ? <Text accessibilityLiveRegion="polite" style={{ color: c.danger }}>{error}</Text> :
          !messages ? <ActivityIndicator color={c.accent} accessibilityLabel="正在读取消息" /> :
            !messages.length ? <Text style={{ color: c.muted }}>暂无可预览的消息</Text> :
              messages.map((message, i) => (
                <View key={i} style={{ gap: 5, paddingVertical: 5 }}>
                  <Text style={{ fontWeight: '600', fontSize: 13, color: message.role === 'user' ? c.muted : c.accent }}>
                    {message.role === 'user' ? '你' : engine}
                  </Text>
                  <Text selectable style={{ color: c.text, fontSize: 15, lineHeight: 23 }}>{message.text}</Text>
                </View>
              ))}
      </ScrollView>
      <Pressable accessibilityRole="button" onPress={onOpen}
        style={({ pressed }) => [styles.open, { backgroundColor: c.accent, opacity: pressed ? 0.8 : 1 }]}>
        <Text style={{ color: c.accentText, fontWeight: '600', fontSize: 15 }}>进入对话</Text>
        <ArrowRight size={18} color={c.accentText} />
      </Pressable>
    </Sheet>
  )
}

const styles = StyleSheet.create({
  content: { paddingHorizontal: 20, paddingVertical: 14, gap: 9 },
  info: { flexDirection: 'row', gap: 10, alignItems: 'center', borderBottomWidth: StyleSheet.hairlineWidth, marginBottom: 5 },
  meta: { fontSize: 13, lineHeight: 19 },
  refresh: { width: 44, height: 44, alignItems: 'center', justifyContent: 'center', marginLeft: 'auto' },
  open: { minHeight: 50, borderRadius: 16, marginHorizontal: 18, marginTop: 10, flexDirection: 'row', gap: 8, alignItems: 'center', justifyContent: 'center' },
})
