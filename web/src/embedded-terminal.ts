import { Terminal } from '@xterm/xterm'
import { FitAddon } from '@xterm/addon-fit'
import '@xterm/xterm/css/xterm.css'
import './embedded-terminal.css'

declare global {
  interface Window {
    ReactNativeWebView?: { postMessage: (value: string) => void }
    oneAgentTerminalOutput?: (value: string) => void
  }
}

const surface = document.querySelector<HTMLElement>('#terminal')
if (surface && window.ReactNativeWebView) {
  const keys = new Map([
    ['ctrl-c', '\x03'], ['esc', '\x1b'], ['tab', '\t'], ['up', '\x1b[A'], ['down', '\x1b[B'],
    ['left', '\x1b[D'], ['right', '\x1b[C'],
  ])
  const post = (frame: object) => window.ReactNativeWebView?.postMessage(JSON.stringify(frame))
  const term = new Terminal({
    fontFamily: 'ui-monospace, monospace',
    fontSize: 12,
    scrollback: 1500,
    theme: { background: '#101319', foreground: '#e4e8ef', cursor: '#aad8ff' },
  })
  const fit = new FitAddon()
  term.loadAddon(fit)
  term.open(surface)
  const sendInput = (bytes: Uint8Array) => {
    for (let offset = 0; offset < bytes.length; offset += 4096) {
      const data = bytes.subarray(offset, offset + 4096)
      post({ type: 'input', data: btoa(String.fromCharCode(...data)) })
    }
  }
  const encoder = new TextEncoder()
  term.onData(value => sendInput(encoder.encode(value)))
  term.onBinary(value => sendInput(Uint8Array.from(value, char => char.charCodeAt(0))))
  term.onResize(({ cols, rows }) => post({ type: 'resize', cols, rows }))
  window.oneAgentTerminalOutput = value => {
    term.write(Uint8Array.from(atob(value), char => char.charCodeAt(0)))
  }
  for (const button of document.querySelectorAll<HTMLButtonElement>('button[data-key]')) {
    button.addEventListener('click', () => {
      const key = keys.get(button.dataset.key ?? '')
      if (key) sendInput(encoder.encode(key))
    })
  }
  const size = new ResizeObserver(() => fit.fit())
  size.observe(surface)
  fit.fit()
  post({ type: 'ready', cols: term.cols, rows: term.rows })
}
