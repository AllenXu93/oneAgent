import { useEffect, useRef, useState } from 'react'
import { AppState, Modal, Pressable, StyleSheet, Text, View } from 'react-native'
import { useSafeAreaInsets } from 'react-native-safe-area-context'
import { WebView, type WebViewMessageEvent, type WebViewProps } from 'react-native-webview'

import { refOf, type Ref } from '@/lib/api'
import { Socket } from '@/lib/stream'
import { useTheme } from '@/lib/theme'

type TerminalInput =
  | { type: 'ready' | 'resize'; cols: number; rows: number }
  | { type: 'input'; data: string }

function readInput(text: string): TerminalInput | undefined {
  try {
    const frame = JSON.parse(text)
    if (frame.type === 'input' && typeof frame.data === 'string' && frame.data.length <= 22_000 &&
      frame.data.length > 0 && /^[A-Za-z0-9+/]+={0,2}$/.test(frame.data)) {
      return { type: 'input', data: frame.data }
    }
    if ((frame.type === 'ready' || frame.type === 'resize') &&
      Number.isInteger(frame.cols) && frame.cols > 0 && frame.cols <= 500 &&
      Number.isInteger(frame.rows) && frame.rows > 0 && frame.rows <= 500) {
      return { type: frame.type, cols: frame.cols, rows: frame.rows }
    }
  } catch {
    return undefined
  }
}

export function RemoteTerminal({ gateway, token, session, onClose }: {
  gateway: string
  token: string
  session: Ref
  onClose: () => void
}) {
  const { c, reduceMotion } = useTheme()
  const insets = useSafeAreaInsets()
  const web = useRef<WebView<WebViewProps>>(null)
  const socket = useRef<WebSocket | null>(null)
  const size = useRef({ type: 'resize', cols: 80, rows: 24 })
  const connectTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const [status, setStatus] = useState('正在连接会话所在机器…')
  const base = gateway.replace(/\/+$/, '')
  const page = base + '/app/terminal.html'

  useEffect(() => {
    const clear = () => {
      clearTimeout(connectTimer.current)
      const current = socket.current
      socket.current = null
      current?.close()
    }
    const sub = AppState.addEventListener('change', next => {
      if (next === 'background') {
        clear()
        onClose()
      }
    })
    connectTimer.current = setTimeout(() => setStatus('终端页面未能加载，请关闭后重试。'), 12_000)
    return () => {
      sub.remove()
      clear()
    }
  }, [onClose])

  function relay(e: WebViewMessageEvent) {
    if (e.nativeEvent.url !== page) return
    const frame = readInput(e.nativeEvent.data)
    if (!frame) return
    if (frame.type !== 'input') size.current = { type: 'resize', cols: frame.cols, rows: frame.rows }
    if (frame.type === 'ready' && !socket.current) {
      const address = base.replace(/^http/i, 'ws') + '/v1/sessions/' + encodeURIComponent(refOf(session)) + '/terminal'
      const ws = new Socket(address, null, { headers: { Authorization: 'Bearer ' + token } })
      socket.current = ws
      ws.onopen = () => ws.send(JSON.stringify(size.current))
      ws.onmessage = ({ data }) => {
        if (socket.current !== ws || typeof data !== 'string') return
        let message
        try { message = JSON.parse(data) } catch { return }
        switch (message.type) {
        case 'ready':
          clearTimeout(connectTimer.current)
          setStatus('')
          break
        case 'output':
          if (typeof message.data === 'string' && /^[A-Za-z0-9+/]+={0,2}$/.test(message.data)) {
            web.current?.injectJavaScript(`window.oneAgentTerminalOutput?.(${JSON.stringify(message.data)}); true;`)
          }
          break
        case 'exit':
        case 'error':
          clearTimeout(connectTimer.current)
          setStatus(message.type === 'exit' ? '终端已结束' : String(message.error || '无法打开终端'))
          socket.current = null
          ws.close()
          break
        }
      }
      ws.onerror = () => {
        if (socket.current === ws) setStatus('无法连接终端，请确认机器在线并已启用远程控制。')
      }
      ws.onclose = () => {
        clearTimeout(connectTimer.current)
        if (socket.current === ws) setStatus(current => current.startsWith('无法连接') ? current : '终端连接已断开')
      }
    } else if (socket.current?.readyState === WebSocket.OPEN && frame.type !== 'ready') {
      socket.current.send(JSON.stringify(frame))
    }
  }

  return (
    <Modal visible animationType={reduceMotion ? 'none' : 'fade'} onRequestClose={onClose}>
      <View style={[styles.screen, { backgroundColor: c.canvas, paddingTop: insets.top, paddingBottom: insets.bottom }]}>
        <View style={styles.header}>
          <Text style={{ color: c.text, fontWeight: '600' }} numberOfLines={1}>终端 · {session.machine}</Text>
          <Pressable accessibilityRole="button" onPress={onClose} hitSlop={10}>
            <Text style={{ color: c.text }}>关闭</Text>
          </Pressable>
        </View>
        {!!status && <Text style={[styles.status, { color: c.text }]} accessibilityLiveRegion="polite">{status}</Text>}
        <WebView<WebViewProps>
          ref={web}
          source={{ uri: page }}
          originWhitelist={[base]}
          onShouldStartLoadWithRequest={request => request.url === page}
          onMessage={relay}
          onError={() => setStatus('终端页面未能加载，请关闭后重试。')}
          onHttpError={() => setStatus('终端页面未能加载，请检查服务器版本。')}
          setSupportMultipleWindows={false}
          sharedCookiesEnabled={false}
          thirdPartyCookiesEnabled={false}
          mixedContentMode="never"
          allowFileAccess={false}
          allowFileAccessFromFileURLs={false}
          allowUniversalAccessFromFileURLs={false}
          incognito
          style={styles.screen}
        />
      </View>
    </Modal>
  )
}

const styles = StyleSheet.create({
  screen: { flex: 1 },
  header: { paddingHorizontal: 16, minHeight: 44, flexDirection: 'row', alignItems: 'center', justifyContent: 'space-between', gap: 10 },
  status: { paddingHorizontal: 16, paddingBottom: 8 },
})
