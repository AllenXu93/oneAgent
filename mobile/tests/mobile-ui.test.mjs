import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import ts from 'typescript'

// Exercise the real styles and JSX without mounting native views or opening a picker.
const require = createRequire(import.meta.url)
function component(file, mocks) {
  const source = readFileSync(new URL('../src/' + file, import.meta.url), 'utf8')
  const { outputText } = ts.transpileModule(source, {
    fileName: file,
    compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS, jsx: ts.JsxEmit.ReactJSX },
  })
  const exports = {}
  new Function('exports', 'require', outputText)(exports, name => mocks[name] ?? require(name))
  return exports
}

function luminance(hex) {
  const [r, g, b] = hex.slice(1).match(/../g).map(value => {
    const v = parseInt(value, 16) / 255
    return v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4
  })
  return 0.2126 * r + 0.7152 * g + 0.0722 * b
}
function contrast(a, b) {
  const [low, high] = [luminance(a), luminance(b)].sort((x, y) => x - y)
  return (high + 0.05) / (low + 0.05)
}

const theme = component('lib/theme.ts', { 'react-native': { Platform: { select: () => 'monospace' } } })
for (const scheme of ['light', 'dark']) {
  const c = theme.paletteFor(scheme)
  test(scheme + ' status labels remain readable in the list and conversation', () => {
    for (const key of ['warning', 'danger', 'success', 'running', 'muted']) {
      for (const bg of [c.canvas, c.sidebar]) assert.ok(contrast(c[key], bg) >= 4.5, key + ' on ' + bg)
    }
    assert.notEqual(c.running, c.warning)
  })

  test(scheme + ' busy composer keeps a visible progress indicator and locks submission', () => {
    let button, spinner
    const box = ({ children }) => children
    const noop = () => null
    const { Composer } = component('components/Composer.tsx', {
      'react-native': {
        StyleSheet: { create: styles => styles }, View: box, Text: box, TextInput: noop,
        Pressable: props => { if (props.children?.type === indicator) button = props; return props.children },
        ActivityIndicator: indicator,
      },
      'lucide-react-native': {},
      '@/lib/theme': { useTheme: () => ({ c, scheme }) },
      '@/lib/composerDrafts': component('lib/composerDrafts.ts', {}),
      './DraftImages': { AddImages: noop, DraftImages: noop },
    })
    function indicator(props) { spinner = props; return null }
    renderToStaticMarkup(createElement(Composer, { sending: true, canQueue: false }))
    assert.equal(button.disabled, true)
    const style = typeof button.style === 'function' ? button.style({ pressed: false }) : button.style
    assert.ok(contrast(spinner.color, Object.assign({}, ...[style].flat()).backgroundColor) >= 3)
  })
}

const web = require('react-native-web')
const icons = new Proxy({}, { get: () => () => null })
const surfaces = {
  'react-native': web,
  'lucide-react-native': icons,
  '@/lib/theme': { ...theme, useTheme: () => ({ c: theme.paletteFor('light'), scheme: 'light' }) },
}

test('search results retain active filters and do not offer an inactive workspace switch', () => {
  const { SessionListHeader } = component('components/SessionListHeader.tsx', {
    ...surfaces,
    './StatusDot': component('components/StatusDot.tsx', surfaces),
  })
  const props = {
    query: '', mode: 'workspace', summary: [2, 4], statusChoices: ['待回答'],
    filterCount: 1, filtering: true, resultCount: 2, unreadCount: 1,
  }
  const normal = renderToStaticMarkup(createElement(SessionListHeader, props))
  assert.match(normal, /工作空间/)
  assert.match(normal, /待回答，2 条会话/)
  const search = renderToStaticMarkup(createElement(SessionListHeader, { ...props, query: 'draft' }))
  assert.match(search, /搜索结果/)
  assert.match(search, /清除条件/)
  assert.match(search, /未读 1/)
  assert.doesNotMatch(search, /工作空间/)
})

test('the collapsed queue shows the first message and image count without rendering later drafts', () => {
  const { MessageQueue } = component('components/MessageQueue.tsx', {
    ...surfaces, './Sheet': { Sheet: ({ children }) => children },
  })
  const items = [
    { turnID: 'one', text: 'first', images: [{}, {}], steerable: false },
    { turnID: 'two', text: 'second', images: [], steerable: true },
  ]
  const summary = renderToStaticMarkup(createElement(MessageQueue, { items }))
  assert.match(summary, /已排队 2 条/)
  assert.match(summary, /2 张图片 · first/)
  assert.doesNotMatch(summary, /second|转入当前|撤回/)
  const restored = [{ turnID: 'one', text: '', images: [], steerable: false }]
  assert.match(renderToStaticMarkup(createElement(MessageQueue, { items: restored })), /无文字预览/)
})

test('model, effort and Fast share the conversation picker while new chats keep separate options', () => {
  const { ModelEffortSheets } = component('components/ModelEffortSheets.tsx', {
    ...surfaces,
    './Sheet': {
      Sheet: ({ children }) => children, SheetSection: web.View,
      MenuRow: ({ label }) => label,
    },
    '@/lib/format': { effortLabel: level => level },
  })
  const render = picker => renderToStaticMarkup(createElement(ModelEffortSheets, {
    picker, models: [{ id: 'Model-A' }], efforts: ['high'], fast: { active: true },
  }))
  assert.match(render('settings'), /Fast 模式.*Model-A.*high/)
  assert.doesNotMatch(render('model'), /Fast 模式|high/)
  assert.doesNotMatch(render('effort'), /Model-A|Fast 模式/)
})

test('a nested session exposes unread, pin, response and machine states to the screen reader', () => {
  const { SessionRow } = component('components/SessionRow.tsx', {
    ...surfaces,
    '@/lib/format': component('lib/format.ts', {}),
    './StatusDot': component('components/StatusDot.tsx', surfaces),
  })
  const row = renderToStaticMarkup(createElement(SessionRow, {
    rowKey: 'session:example', unread: true, childCount: 3, followed: true,
    onFollow: () => {}, onToggle: () => {}, onPress: () => {}, onReveal: () => {},
    session: {
      status: 'incomplete', incomplete_reason: 'input_required', pin: { value: true },
      native_id: 'child', parent_thread_id: 'parent', machine: 'demo', title: 'answer', engine: 'codex',
    },
  }))
  assert.match(row, /打开子 Agent answer，待回答，已置顶，未读，demo，codex/)
  assert.match(row, /展开 answer 的子 Agent，3 个/)
  assert.match(row, /取消关注 answer/)
})

test('gateway editing starts with a blank, masked credential even with an existing connection', () => {
  const { GatewayForm } = component('components/GatewayLogin.tsx', {
    ...surfaces,
    'expo-router': {}, 'react-native-safe-area-context': {}, '@/lib/api': {}, '@/lib/connection': {},
    '@/lib/auth': { useAuth: () => ({ gateway: 'https://demo.invalid', token: 'old-bearer' }) },
  })
  const form = renderToStaticMarkup(createElement(GatewayForm, { mode: 'gateway' }))
  assert.match(form, /demo\.invalid/)
  assert.match(form, /type="password"/)
  assert.doesNotMatch(form, /old-bearer/)
})

test('settings unmounts usage while switching and creates a new panel for the next connection', () => {
  let scope = 'old-connection'
  let groupState = 0
  const usageKeys = []
  const runtime = require('react/jsx-runtime')
  const { default: Settings } = component('app/settings.tsx', {
    ...surfaces,
    react: {
      useState: initial => [initial === null && ++groupState === 2 ? 'usage' : initial, () => {}],
      useMemo: compute => compute(),
      useEffect: () => {},
    },
    'react/jsx-runtime': {
      ...runtime,
      jsx: (type, props, key) => {
        if (type.name === 'UsagePanel') usageKeys.push(key)
        return runtime.jsx(type, props, key)
      },
    },
    'expo-constants': { default: {} },
    'expo-router': { router: { canGoBack: () => false } },
    'react-native-safe-area-context': { useSafeAreaInsets: () => ({ top: 0, right: 0, bottom: 0, left: 0 }) },
    '@/components/CompletionNotifications': { useNotificationSettings: () => ({ prefs: { enabled: false } }) },
    '@/components/Sheet': { MenuRow: ({ label }) => label, Sheet: ({ children }) => children },
    '@/components/GatewayLogin': {},
    '@/lib/auth': { useAuth: () => ({ signedIn: true, gateway: 'https://mock.invalid', token: 'mock-key' }) },
    '@/lib/gatewayStream': { useGatewayFeed: () => ({ scope }) },
    '@/lib/api': {}, '@/lib/cache': {}, '@/lib/format': component('lib/format.ts', {}), '@/lib/tree': {},
  })
  for (const connection of ['old-connection', '', 'new-connection']) {
    scope = connection
    groupState = 0
    renderToStaticMarkup(createElement(Settings))
  }
  assert.deepEqual(usageKeys, ['old-connection', 'new-connection'])
})
