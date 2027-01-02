import assert from 'node:assert/strict'
import { createRequire } from 'node:module'
import test from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { component } from './component.mjs'

const require = createRequire(import.meta.url)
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
    for (const bg of [c.canvas, c.tint]) assert.ok(contrast(c.accent, bg) >= 4.5)
    assert.ok(contrast(c.accentText, c.accent) >= 4.5)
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
const engines = ['agy', 'claude', 'codex', 'grok', 'pi']
const surfaces = {
  '@/components/Sheet': {
    Sheet: ({ visible, children }) => visible ? children : null,
    SheetSection: ({ children }) => children,
    MenuRow: ({ label }) => label,
  },
  ...Object.fromEntries(engines.map(id => [`../../assets/engines/${id}.png`, { uri: `/engines/${id}.png` }])),
  'react-native': web,
  '@/lib/popupMotion': component('lib/popupMotion.ts', { 'react-native': web }),
  'lucide-react-native': icons,
  '@/lib/theme': { ...theme, useTheme: () => ({ c: theme.paletteFor('light'), scheme: 'light', display: theme.defaults }) },
}

test('outgoing messages reserve thumbnail space without inheriting the composer scroll strip', () => {
  const strips = [], previews = [], photos = []
  const native = {
    ...web,
    ScrollView: ({ style, children }) => { strips.push(web.StyleSheet.flatten(style)); return children },
    Pressable: ({ style, children, accessibilityLabel }) => {
      if (accessibilityLabel.startsWith('预览')) previews.push(web.StyleSheet.flatten(style))
      return children
    },
    Image: props => { photos.push(props); return null },
  }
  const thumbnails = component('components/SafeThumbnail.tsx', { 'react-native': native, '@/lib/imageZoom': {} })
  const drafts = component('components/DraftImages.tsx', {
    ...surfaces, 'react-native': native, '@/lib/api': {}, '@/lib/imageDrafts': {}, '@/lib/results': {},
    './ImageLightbox': {}, './SafeThumbnail': thumbnails,
  })
  const { EchoRow } = component('components/TurnView.tsx', {
    ...surfaces, 'react-native': native, '@/lib/conversationPaging': {}, '@/lib/polling': {},
    '../../../../shared/conversation-summary.ts': {}, '@/lib/turnDetail': {}, '@/lib/format': { clock: () => '12:00' }, '@/lib/turns': {},
    '@/lib/fileLinkContext': {}, '@/lib/fileLinks': {}, '@/lib/promptDisplay': {},
    './CopyText': {}, './ResultMedia': {}, './TurnResults': {}, './DraftImages': drafts,
    './MarkdownView': { MarkdownView: ({ value }) => 'markdown:' + value },
  })
  const images = [{ uri: 'file:///screen.png', width: 942, height: 2048 }, { uri: 'file:///second.png' }]
  const html = renderToStaticMarkup(createElement(EchoRow, { text: '**截图**', images, state: '发送中', pending: true }))
  assert.match(html, /markdown:\*\*截图\*\*/)
  assert.equal(strips.length, 0)
  assert.deepEqual(previews, [{ width: 148, height: 98 }, { width: 148, height: 98 }])
  assert.deepEqual(photos.map(p => p.source.uri), images.map(p => p.uri))
  assert.ok(photos.every(p => p.resizeMode === 'contain'))
  renderToStaticMarkup(createElement(drafts.DraftImages, { images, onRemove: () => {} }))
  assert.equal(strips.length, 1)
  assert.equal(strips[0].flexGrow, 0)
  assert.equal(strips[0].height, 62)
  assert.deepEqual(previews.at(-1), { width: 58, height: 58 })
})

test('Markdown wraps two columns in the bubble and limits scrolling to wide tables and code', () => {
  const scrolls = [], cells = []
  const native = {
    ...web,
    View: ({ style, children }) => {
      const flat = web.StyleSheet.flatten(style)
      if (flat?.flexBasis) cells.push(flat)
      return children
    },
    ScrollView: props => { scrolls.push(props); return props.children },
  }
  const { MarkdownView } = component('components/MarkdownView.tsx', {
    ...surfaces, 'react-native': native, '@/lib/fileLinkContext': { useFileLinks: () => null, SessionLinkContext: require('react').createContext(null) },
    '@/lib/fileLinks': {}, './CopyText': { CopyText: () => null },
    'react-native-marked': {
      Renderer: class { getKey() { return 'block' } },
      useMarkdown(value, { renderer, styles }) {
        if (value === 'code') return renderer.code('echo hello', 'sh', styles.code, styles.codeText)
        const row = values => values.map(text => [createElement(web.Text, { key: text }, text)])
        const extra = value === 'wide' ? ['备注'] : []
        return [renderer.table(row(['级别', '内容', ...extra]), [row(['P2', '会自动换行的长描述', ...extra])],
          styles.table, styles.tableRow, styles.tableCell), createElement(web.Text, { key: 'after' }, '后续正文')]
      },
    },
  })
  const render = value => renderToStaticMarkup(createElement(MarkdownView, { value }))
  assert.match(render('narrow'), /P2.*长描述.*后续正文/)
  assert.equal(scrolls.length, 0)
  assert.deepEqual(cells.map(style => style.flexGrow), [1, 2, 1, 2])
  assert.ok(cells.every(style => style.flexShrink === 1))
  assert.match(render('wide'), /备注/)
  assert.match(render('code'), /echo hello/)
  assert.equal(scrolls.length, 2)
  for (const scroll of scrolls) {
    assert.equal(scroll.horizontal, true)
    assert.equal(web.StyleSheet.flatten(scroll.style).flexGrow, 0)
    assert.equal(web.StyleSheet.flatten(scroll.contentContainerStyle).alignItems, 'flex-start')
  }
})

test('search results retain active filters and do not offer an inactive workspace switch', () => {
  const { ListTabs, ListToolbar } = component('components/SessionNavigation.tsx', surfaces)
  const { SessionListHeader } = component('components/SessionListHeader.tsx', {
    ...surfaces,
    './StatusDot': component('components/StatusDot.tsx', surfaces),
  })
  const props = {
    query: '', machine: 'all', summary: [2, 4], statusChoices: ['待回答'],
    filterCount: 1, filtering: true, resultCount: 2, unreadCount: 1,
  }
  const normal = renderToStaticMarkup(createElement(SessionListHeader, props))
  const tabs = renderToStaticMarkup(createElement(ListTabs, { mode: 'workspace', unread: 124, bottom: 34 }))
  assert.match(tabs, /会话，124 条未读/)
  assert.match(tabs, />99\+</)
  const searching = renderToStaticMarkup(createElement(ListToolbar, { ...props, searching: true, query: 'draft' }))
  assert.match(searching, /退出搜索/)
  assert.match(searching, /清除搜索/)
  assert.doesNotMatch(searching, /新建会话/)
  assert.match(tabs, /会话.*助理.*工作空间.*更多/)
  assert.doesNotMatch(tabs, /看板|设置/)
  const bar = renderToStaticMarkup(createElement(ListToolbar, props))
  assert.match(bar, /全部机器/)
  assert.match(bar, /新建会话/)
  assert.doesNotMatch(bar, /工作空间|看板/)
  const { MoreActions } = component('components/SessionNavigation.tsx', surfaces)
  const actions = renderToStaticMarkup(createElement(MoreActions, { bottom: 0 }))
  assert.match(actions, /看板.*设置/)
  assert.doesNotMatch(normal, /新建会话|工作空间|看板/)
  assert.match(normal, /待回答，2 条会话/)
  assert.match(normal, /运行中，4 条会话/)
  assert.match(normal, />待回答 2</)
  assert.match(normal, />运行中 4</)
  const search = renderToStaticMarkup(createElement(SessionListHeader, { ...props, query: 'draft' }))
  assert.match(search, /匹配 2 条会话/)
  assert.match(search, /清除条件/)
  assert.match(search, /未读 1/)
  assert.match(search, />置顶</)
  assert.doesNotMatch(search, /关注/)
  assert.doesNotMatch(search, /工作空间/)
})

test('directory rows select the exact machine path even for duplicate project names', () => {
  const buttons = []
  const results = []
  const { DirectoryPicker } = component('components/LocationPicker.tsx', {
    ...surfaces,
    'react-native': {
      ...web,
      Pressable: props => { buttons.push(props); return createElement(web.Pressable, props) },
      useWindowDimensions: () => ({ height: 640, width: 320 }),
      FlatList: ({ data, renderItem }) => data.map(item => createElement('div', { key: item.path }, renderItem({ item }))),
    },
    './RemoteDirectories': {},
    '@/lib/directories': { filterDirectories: choices => choices, isAbsoluteDirectory: () => false },
    '@/lib/format': { relative: () => '刚刚' },
    './Sheet': { ...component('components/Sheet.tsx', { ...surfaces, 'react-native-svg': {}, 'react-native-safe-area-context': {} }),
      Sheet: ({ children }) => children },
  })
  const paths = ['/code/app', '/new tree/app']
  const html = renderToStaticMarkup(createElement(DirectoryPicker, {
    machine: 'mac', current: paths[0], onChoose: path => results.push(path),
    choices: paths.map((path, i) => ({ path, name: 'app', worktree: !!i })),
  }))
  for (const path of paths) assert.ok(html.includes(path))
  assert.match(html, /Worktree/)
  assert.match(html, /编辑目录路径/)
  const rows = buttons.filter(button => button.accessibilityRole === 'button' && button.accessibilityState)
  assert.deepEqual(rows.map(row => row.accessibilityState.selected), [true, false])
  assert.deepEqual(results, [])
  rows[1].onPress()
  assert.deepEqual(results, [paths[1]])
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

test('recent and workspace titles truncate at the end of the first line without shortening the full title', () => {
  const title = '请阅读文件 /Users/demo/project/src/very-long-file-name.txt 的全部内容并总结主要变更'
  const titles = []
  const { SessionRow } = component('components/SessionRow.tsx', {
    ...surfaces,
    'react-native': {
      ...web,
      Text: props => {
        if (props.children === title) titles.push([props.numberOfLines, props.ellipsizeMode])
        return createElement(web.Text, props)
      },
    },
    '@/lib/format': component('lib/format.ts', {}),
    './StatusDot': component('components/StatusDot.tsx', surfaces),
  })
  for (const workspaceTree of [false, true]) {
    const row = renderToStaticMarkup(createElement(SessionRow, {
      session: { title, status: 'running', machine: 'demo' },
      workspaceTree, depth: workspaceTree ? 2 : 0, unread: true,
    }))
    assert.ok(row.includes('打开会话 ' + title + '，运行中'))
  }
  assert.deepEqual(titles, [[1, 'tail'], [1, 'tail']])
})

test('session rows show the engine icon once and replace the model with the project directory', () => {
  const { SessionRow } = component('components/SessionRow.tsx', {
    ...surfaces,
    'react-native': { ...web, Image: ({ source }) => createElement('img', { src: source.uri }) },
    '@/lib/format': component('lib/format.ts', {}),
    './StatusDot': component('components/StatusDot.tsx', surfaces),
  })
  for (const engine of [...engines, 'custom']) {
    const row = renderToStaticMarkup(createElement(SessionRow, {
      session: {
        engine, machine: 'demo', model: 'model-a', title: 'review', status: 'done',
        project_name: 'oneAgent', project_path: '/repo', cwd: '/repo/mobile',
        parent_thread_id: 'root', native_id: 'agent', updated_at: new Date().toISOString(),
      },
      label: 'Agent · review', depth: 1, agentDepth: 1, childCount: 12, expanded: true, onToggle: () => {},
    }))
    assert.ok(row.includes('demo，' + engine + '，oneAgent/mobile'))
    assert.match(row, /收起 Agent · review 的子 Agent，12 个/)
    const visible = row.replace(/<[^>]*>/g, '')
    assert.match(visible, /Agent · review/)
    assert.match(row, />oneAgent\/mobile · demo</)
    assert.doesNotMatch(row, /model-a/)
    assert.doesNotMatch(visible, /子 Agent/)
    assert.equal(visible.match(/刚刚/g)?.length, 1)
    if (engine === 'custom') assert.match(row, />C</)
    else assert.equal(row.split(`<img src="/engines/${engine}.png"`).length - 1, 1)
  }
})

test('status and time share a trailing column outside the child disclosure', () => {
  const { SessionRow } = component('components/SessionRow.tsx', {
    ...surfaces, '@/lib/format': component('lib/format.ts', {}),
    './StatusDot': { StatusDot: () => 'STATUS' },
    'lucide-react-native': { ...icons, Pin: () => 'PIN', ChevronRight: () => 'EXPAND' },
    'react-native': {
      ...web,
      Pressable: ({ children, style, accessibilityState }) => {
        const flat = web.StyleSheet.flatten(style)
        const tag = accessibilityState ? 'button' : flat.alignItems === 'flex-end' ? 'aside' : 'main'
        return createElement(tag, null, children)
      },
    },
  })
  for (const childCount of [0, 3]) {
    const html = renderToStaticMarkup(createElement(SessionRow, {
      session: { title: 'title', machine: 'mac', status: 'failed', updated_at: new Date().toISOString(), pin: { value: true } },
      childCount, onToggle: () => {},
    }))
    assert.match(html, /<main>.*title.*PIN.*mac.*<\/main>/)
    assert.match(html, /<aside>.*STATUS.*刚刚.*<\/aside>/)
    assert.equal(html.includes('EXPAND'), !!childCount)
    assert.equal(html.match(/刚刚/g)?.length, 1)
  }
})

test('running rows have a spinner, other alerts have dots and status names remain accessible', () => {
  const tones = []
  const { SessionRow } = component('components/SessionRow.tsx', {
    ...surfaces,
    '@/lib/format': component('lib/format.ts', {}),
    './StatusDot': { StatusDot: ({ tone }) => { tones.push(tone); return null } },
  })
  for (const [status, label] of [['in_progress', '运行中'], ['waiting', '待回答'], ['failed', '失败'], ['done', '已完成']]) {
    const row = renderToStaticMarkup(createElement(SessionRow, { session: { title: 'demo', status } }))
    assert.ok(row.includes('打开会话 demo，' + label))
    assert.equal(row.includes('role="progressbar"'), status === 'in_progress')
    assert.doesNotMatch(row.replace(/<[^>]*>/g, ''), /运行中|待回答|失败|已完成/)
  }
  for (const [reason, label] of [['approval_required', '待审批'], ['input_required', '待回答']]) {
    const row = renderToStaticMarkup(createElement(SessionRow, {
      session: { title: 'demo', status: 'in_progress', incomplete_reason: reason },
    }))
    assert.ok(row.includes('>' + label + '<'))
    assert.doesNotMatch(row, /role="progressbar"/)
  }
  assert.deepEqual(tones, ['wait', 'fail'])
})

test('only folded branches and agent groups signal hidden activity without changing parent status', () => {
  const { SessionRow, BranchRow } = component('components/SessionRow.tsx', {
    ...surfaces,
    '@/lib/format': component('lib/format.ts', {}),
    './StatusDot': component('components/StatusDot.tsx', surfaces),
  })
  for (const expanded of [false, true]) {
    const parent = renderToStaticMarkup(createElement(SessionRow, {
      session: { status: 'completed', title: 'review' },
      childCount: 2, onToggle: () => {}, hiddenRunning: !expanded, expanded,
    }))
    assert.match(parent, /打开会话 review，已完成/)
    assert.equal(parent.includes('有子 Agent 运行中'), !expanded)
    assert.equal(parent.includes('role="progressbar"'), !expanded)
    const branch = renderToStaticMarkup(createElement(BranchRow, {
      row: { workspace: true, name: 'demo', depth: 0, hiddenRunning: !expanded }, open: expanded,
    }))
    assert.equal(branch.includes('有会话运行中'), !expanded)
    assert.equal(branch.includes('role="progressbar"'), !expanded)
  }
})

test('a nested session exposes unread, pin, response and machine states to the screen reader', () => {
  const { SessionRow } = component('components/SessionRow.tsx', {
    ...surfaces,
    '@/lib/format': component('lib/format.ts', {}),
    './StatusDot': component('components/StatusDot.tsx', surfaces),
  })
  const row = renderToStaticMarkup(createElement(SessionRow, {
    rowKey: 'session:example', unread: true, childCount: 3,
    onToggle: () => {}, onPress: () => {}, onReveal: () => {},
    session: {
      status: 'incomplete', incomplete_reason: 'input_required', pin: { value: true },
      native_id: 'child', parent_thread_id: 'parent', machine: 'demo', title: 'answer', engine: 'codex',
    },
  }))
  assert.match(row, /打开子 Agent answer，待回答，已置顶，未读，demo，codex/)
  assert.doesNotMatch(row, />待回答</)
  assert.match(row, /展开 answer 的子 Agent，3 个/)
  assert.doesNotMatch(row, /关注/)
})

test('cold launch covers credential restore and only waits for an empty, healthy home feed', () => {
  let auth = { ready: false, signedIn: false }
  let feed = { list: null, error: '' }
  let path = '/'
  let blocking
  const mark = component('components/LaunchMark.tsx', {
    ...surfaces,
    'react-native': { ...web, useWindowDimensions: () => ({ width: 320, height: 568 }) },
    'react-native-svg': { default: ({ children }) => children, Path: () => null, __esModule: true },
    '../../assets/splash-icon.png': { uri: '/splash-icon.png' },
  })
  const { LaunchScreen } = component('components/LaunchScreen.tsx', {
    ...surfaces,
    'react-native': { ...web, Animated: { ...web.Animated, View: ({ children, pointerEvents }) => {
      if (pointerEvents) blocking = pointerEvents !== 'none'
      return children
    } } },
    'expo-router': { usePathname: () => path },
    'expo-splash-screen': {},
    './LaunchMark': mark,
    '@/lib/auth': { useAuth: () => auth },
    '@/lib/gatewayStream': { useGatewayFeed: () => feed },
  })
  const render = () => renderToStaticMarkup(createElement(LaunchScreen, { onFinish() {} }))
  const html = render()
  assert.match(html, /正在读取连接设置/)
  for (const name of ['Claude', 'Codex', 'Antigravity', 'Pi', 'Grok']) assert.ok(html.includes(name))
  assert.equal(blocking, true)
  auth = { ready: true, signedIn: false }
  render()
  assert.equal(blocking, false)
  auth.signedIn = true
  assert.match(render(), /正在加载会话/)
  assert.equal(blocking, true)
  path = '/session'
  render()
  assert.equal(blocking, false)
  path = '/'
  for (feed of [{ list: null, error: 'offline' }, { list: { sessions: [] }, error: '' }]) {
    render()
    assert.equal(blocking, false)
  }
})

test('gateway editing starts with a blank, masked credential even with an existing connection', () => {
  const { GatewayForm } = component('components/GatewayLogin.tsx', {
    ...surfaces,
    './LaunchMark': {}, 'expo-router': {}, 'react-native-safe-area-context': {}, '@/lib/api': {}, '@/lib/connection': {},
    '@/lib/config': require('../src/lib/config.ts'),
    '@/lib/auth': { useAuth: () => ({ gateway: 'https://demo.invalid', token: 'old-bearer' }) },
  })
  const form = renderToStaticMarkup(createElement(GatewayForm, { mode: 'gateway' }))
  assert.match(form, /令牌将发送至 https:\/\/demo\.invalid/)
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
    '@/components/UsagePanel': { UsagePanel: function UsagePanel() { return null } },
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

const paging = component('lib/conversationPaging.ts', {})

test('conversation navigation keeps page controls for a single long reply and caps the turn rail', () => {
  const { ConversationPager } = component('components/ConversationPager.tsx', {
    ...surfaces, '@/lib/conversationPaging': paging,
  })
  const render = (count, height) => renderToStaticMarkup(createElement(ConversationPager, {
    count, height, first: 0, canGoUp: true, canGoDown: false,
  }))
  const single = render(1, 500)
  assert.match(single, /向上翻一屏/)
  assert.match(single, /向下翻一屏/)
  assert.doesNotMatch(single, /按对话轮次跳转/)
  assert.doesNotMatch(render(20, 128), /按对话轮次跳转/)
  assert.match(render(200, 500), /按对话轮次跳转/)
  assert.equal(paging.turnAtPosition(-8, 144, 200), 0)
  assert.equal(paging.turnAtPosition(5, 144, 200), 0)
  assert.equal(paging.turnAtPosition(72, 144, 200), 100)
  assert.equal(paging.turnAtPosition(139, 144, 200), 199)
  assert.equal(paging.turnAtPosition(167, 144, 200), 199)
})

test('pager taps move by screen while holding up finds my input and holding down returns to latest', () => {
  const buttons = []
  const calls = []
  const { ConversationPager } = component('components/ConversationPager.tsx', {
    ...surfaces, '@/lib/conversationPaging': paging,
    'react-native': { ...web, Pressable: props => { buttons.push(props); return null } },
  })
  renderToStaticMarkup(createElement(ConversationPager, {
    count: 1, height: 500, first: 0, canGoUp: true, canGoDown: true,
    onPage: direction => calls.push(direction),
    onPreviousInput: () => calls.push('previous'),
    onLatest: () => calls.push('latest'),
  }))
  for (const button of buttons) {
    button.onPress()
    button.onLongPress()
  }
  assert.deepEqual(calls, [-1, 'previous', 1, 'latest'])
  assert.match(buttons[0].accessibilityHint, /上一条我发的消息/)
})

test('only linked worktrees get a branch icon and screen reader label, without a path', () => {
  const { SessionRow } = component('components/SessionRow.tsx', {
    ...surfaces,
    'lucide-react-native': { GitBranch: () => createElement('i', null, 'branch-icon') },
    '@/lib/format': component('lib/format.ts', {}),
    './StatusDot': component('components/StatusDot.tsx', surfaces),
  })
  const row = is_worktree => renderToStaticMarkup(createElement(SessionRow, {
    session: { title: 'review', cwd: '/private/worktrees/demo', is_worktree, status: 'done', machine: 'mac' },
  }))
  assert.match(row(true), /独立工作树/)
  assert.match(row(true), /branch-icon/)
  assert.doesNotMatch(row(true), /private\/worktrees/)
  assert.doesNotMatch(row(undefined), /branch-icon|独立工作树/)
})

test('message paging keeps distinct hits and ignores responses after a scope switch', async t => {
  const wire = await import('../src/lib/api.ts')
  const requests = []
  const searchSessions = (...args) => new Promise((resolve, reject) => requests.push({ args, resolve, reject }))
  const refs = []
  let state, focus, slot
  const { useSessionSearch } = component('lib/sessionSearch.ts', {
    './api': { ...wire, api: { searchSessions } },
    'expo-router': { useFocusEffect(effect) { focus = effect } },
    react: {
      useRef(initial) { return refs[slot++] ??= { current: initial } },
      useCallback(fn) { return fn },
      useState(initial) {
        if (initial === 0) return [0, () => {}]
        return [state, next => { state = typeof next === 'function' ? next(state) : next }]
      },
    },
  })
  function render(messages = true) {
    slot = 0
    return useSessionSearch('gateway', 'token', 'scope', { q: 'review', messages })
  }
  t.mock.timers.enable({ apis: ['setTimeout'] })
  render()
  const blur = focus()
  t.mock.timers.tick(250)
  const session = { machine: 'a', engine: 'codex', native_id: 'id' }
  const page = ids => ({ hits: ids.map(id => ({ id, session })), sessions: [session], next_cursor: ids.at(-1) })
  requests[0].resolve(page(['5', '4']))
  await Promise.resolve()
  const loading = render().more()
  assert.equal(requests[1].args[2].after, '4')
  assert.equal(requests[1].args[2].messages, true)
  requests[1].resolve(page(['4', '3']))
  await loading
  assert.deepEqual(render().page.hits.map(hit => hit.id), ['5', '4', '3'])
  assert.equal(render().page.sessions.length, 1)
  const stale = render().more()
  blur()
  assert.equal(requests[2].args[3].aborted, true)
  requests[2].resolve(page(['2']))
  await stale
  assert.equal(render(false).page, undefined)
  assert.equal(render().page, undefined)
  const stop = focus()
  t.mock.timers.tick(250)
  requests[3].reject(new wire.ApiError('unsupported', 404))
  await new Promise(done => setImmediate(done))
  assert.match(render().error, /升级网关/)
  stop()
})

test('message search offers a scope switch and renders the matched passage and its source', () => {
  const { SearchScope, ListToolbar } = component('components/SessionNavigation.tsx', surfaces)
  const { MessageResult } = component('components/SessionPreview.tsx', {
    ...surfaces, '@/lib/api': {}, '@/lib/auth': {}, '@/lib/format': component('lib/format.ts', {}), './Sheet': {}, './StatusDot': {},
  })
  const scope = renderToStaticMarkup(createElement(SearchScope, { messages: true }))
  assert.match(scope, /会话.*aria-selected="true".*消息内容/)
  const input = renderToStaticMarkup(createElement(ListToolbar, { searching: true, messages: true }))
  assert.match(input, /搜索你和 Agent 的消息/)
  const markup = renderToStaticMarkup(createElement(MessageResult, { hit: {
    session: { title: 'review', machine: 'mac', engine: 'codex', cwd: '/code', native_id: 'one' },
    ts: '2022-12-01T12:00:00Z', role: 'user', before: 'old '.repeat(50), match: '目标', after: ' end',
  } }))
  assert.match(markup, /review.*2022-12.*….*>目标<.*end.*你.*mac/)
  assert.doesNotMatch(markup, /old old old old old/)
})

test('board preview only shows the last three chat messages, preserving image order without fetching files', () => {
  const { previewMessages } = component('components/SessionPreview.tsx', {
    ...surfaces, '@/lib/api': {}, '@/lib/auth': {}, '@/lib/format': {}, './Sheet': {}, './StatusDot': {},
  })
  assert.deepEqual(previewMessages([
    { type: 'user', text: '<oneagent-task-context>hidden</oneagent-task-context>\nhello' },
    { type: 'user', text: '<oneagent-task-context>incomplete' },
  ]), [{ role: 'user', text: 'hello' }])
  assert.deepEqual(previewMessages([
    { type: 'user', text: 'old' },
    { type: 'assistant', text: 'first' },
    { type: 'user', parts: [{ type: 'text', text: 'A' }, { type: 'image', attachment_id: 'private' }, { type: 'text', text: 'B' }] },
    { type: 'thinking', text: 'private' },
    { type: 'tool', text: 'private' },
    { type: 'assistant', text: 'last' },
  ]), [
    { role: 'assistant', text: 'first' }, { role: 'user', text: 'A〔图片〕B' }, { role: 'assistant', text: 'last' },
  ])
  assert.equal(previewMessages([{ type: 'user', text: 'y'.repeat(900) }])[0].text.length, 801)
})

test('board distinguishes preview from direct navigation and announces folded questions', () => {
  const { SessionRow } = component('components/SessionRow.tsx', {
    ...surfaces, '@/lib/format': component('lib/format.ts', {}), './StatusDot': {},
  })
  const markup = renderToStaticMarkup(createElement(SessionRow, {
    session: { title: 'example', status: 'done' }, preview: true, childCount: 2,
    hiddenWaiting: true, onToggle: () => {},
  }))
  assert.match(markup, /预览会话 example，已完成/)
  assert.match(markup, /有子 Agent 待处理/)
})

test('dismissed and previous-connection previews discard late responses without marking read', async () => {
  for (const action of ['close', 'switch', 'success', 'message']) {
    let active = true, cleanup, resolve, signal
    const updates = []
    const { SessionPreview } = component('components/SessionPreview.tsx', {
      ...surfaces,
      react: {
        useState: value => [value, next => updates.push(next)],
        useEffect: effect => { cleanup = effect() },
      },
      '@/lib/auth': { useAuth: () => ({ gateway: 'https://example.invalid', token: 'fixture', isCurrentConnection: () => active }) },
      '@/lib/api': { api: {
        events: (_gateway, _token, ref, view, tail, _window, request) => {
          assert.equal(view, 'chat')
          assert.equal(tail, 8)
          assert.equal(_window.before, action === 'message' ? '9007199254740993' : undefined)
          assert.equal(ref.native_id, 'one')
          signal = request
          return new Promise(done => { resolve = done })
        },
        markRead: () => assert.fail('previews are not reads'),
      } },
      '@/lib/format': component('lib/format.ts', {}),
      './Sheet': { Sheet: () => null },
      './StatusDot': component('components/StatusDot.tsx', surfaces),
    })
    renderToStaticMarkup(createElement(SessionPreview, {
      hit: action === 'message' ? { id: '9007199254740993', before: 'A', match: 'match', after: 'B' } : undefined,
      session: { title: 'sample', native_id: 'one', machine: 'test', engine: 'codex', status: 'done' },
    }))
    if (action === 'close') cleanup()
    if (action === 'switch') active = false
    resolve({ events: [{ type: 'assistant', text: 'sample' }] })
    await new Promise(done => setImmediate(done))
    assert.equal(signal.aborted, action === 'close')
    assert.deepEqual(updates, action === 'success' || action === 'message' ? [[{ role: 'assistant', text: 'sample' }]] : [])
    cleanup()
  }
})

test('a new conversation opens before the receipt and follows only its own remote row', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const hooks = []
  let cursor, composer, directory, machine
  const sends = [], routes = []
  const sessions = [{ machine: 'demo', engine: 'claude', native_id: 'other', managed_id: 'another' }]
  const connection = () => true
  const starts = component('lib/startingSession.ts', {})
  let respond, onFocus, bubble, finishRead
  const row = { machine: 'demo', engine: 'claude', native_id: 'new', managed_id: 'run' }
  const { default: NewSession } = component('app/new.tsx', {
    ...surfaces,
    react: {
      ...require('react'),
      useState(initial) {
        const slot = cursor++
        if (!(slot in hooks)) hooks[slot] = initial
        return [hooks[slot], next => { hooks[slot] = next }]
      },
    },
    'react-native': { ...web, Switch: () => null, Keyboard: { dismiss() {} } },
    '@/components/KeyboardInset': { KeyboardInset: () => null },
    '../../assets/icon.png': { uri: '/icon.png' },
    'expo-router': { useLocalSearchParams: () => ({ machine: 'demo' }), useFocusEffect(fn) { onFocus = fn }, router: { replace: target => routes.push(target) } },
    'react-native-safe-area-context': { useSafeAreaInsets: () => ({ top: 0, bottom: 0 }) },
    '@/lib/auth': { useAuth: () => ({ token: 'fixture', isCurrentConnection: connection }) },
    '@/lib/completionDevice': { notificationScope: () => 'demo' },
    '@/lib/gatewayStream': { useGatewayFeed: () => ({ list: { sessions }, groups: [] }) },
    '@/lib/polling': { useAppForeground: () => true },
    '@/lib/startingSession': starts,
    '@/components/TurnView': { EchoRow: props => { bubble = props; return props.state } },
    '@/lib/api': { api: { recentRuns: () => new Promise(resolve => { finishRead = resolve }) } }, '@/lib/directories': { directoryChoices: () => [], directoryName: path => path.split('/').at(-1) },
    '@/lib/format': {}, '@/lib/session-speed': {}, '@/lib/sessionControls': component('lib/sessionControls.ts', {}),
    '@/lib/pendingSend': { prepareSend: (draft, images) => ({ ...draft, images, created: 1000 }) },
    '@/components/Composer': { Composer: props => { composer = props; return null } },
    '@/components/Sheet': { Sheet: () => null },
    '@/components/ModelEffortSheets': { ModelEffortSheets: () => null },
    '@/components/LocationPicker': {
      DirectoryPicker: props => { directory = props; return null },
      MachinePicker: props => { machine = props; return null },
    },
    '@/components/PendingDelivery': {
      usePendingDelivery: () => ({ send: draft => { sends.push(draft); return new Promise(resolve => { respond = resolve }) } }),
    },
  })
  function render() {
    cursor = 0
    return renderToStaticMarkup(createElement(NewSession))
  }
  render()
  const html = render()
  assert.match(html, /新对话.*想做点什么.*选择 Agent，Claude.*选择机器，demo.*选择工作目录，尚未选择/s)
  assert.doesNotMatch(html, /创建并发送|运行位置|首条消息|<textarea/)
  assert.equal(composer.canQueue, false)
  const images = [{ uri: 'fixture:image' }]
  assert.equal(await composer.onSend('', false, images), false)
  render()
  assert.equal(directory.machine, 'demo')
  directory.onChoose('/work/a b')
  render()
  assert.deepEqual(sends, [])
  const sending = composer.onSend('检查构建', false, images)
  const shell = render()
  assert.match(shell, /发送中.*正在启动 Claude/s)
  assert.doesNotMatch(shell, /想做点什么/)
  assert.equal(bubble.text, '检查构建')
  assert.deepEqual(bubble.images, images)
  assert.equal(composer.sending, true)
  assert.equal(await composer.onSend('检查构建', false, images), false)
  respond({ kind: 'create', result: { id: 'run' } })
  assert.equal(await sending, true)
  assert.match(render(), /已发送.*正在同步会话/s)
  const blur = onFocus()
  assert.deepEqual(routes, [])
  t.mock.timers.tick(1000)
  blur()
  finishRead({ sessions: [row] })
  await Promise.resolve()
  assert.deepEqual(routes, [])
  sessions.push(row)
  render()
  onFocus()
  assert.deepEqual(routes, [{ pathname: '/session', params: { machine: 'demo', engine: 'claude', native_id: 'new', title: '新对话' } }])
  const message = starts.openingMessage(connection, row)
  assert.equal(message.text, '检查构建')
  assert.deepEqual(message.images, images)
  assert.equal(starts.openingMessage(connection, sessions[0]), undefined)
  assert.equal(starts.openingMessage(() => true, row), undefined)
  starts.clearOpening(connection, message)
  assert.equal(starts.openingMessage(connection, row), undefined)
  assert.equal(sends.length, 1)
  assert.equal(sends[0].input.cwd, '/work/a b')
  assert.deepEqual(sends[0].images, images)
  assert.equal(machine, undefined)
})

test('new session resolution requires the same machine, engine and a confirmed identity', () => {
  const { startedRow } = component('lib/startingSession.ts', {})
  const draft = { input: { machine: 'demo', engine: 'codex' } }
  const own = { ...draft.input, native_id: 'native', managed_id: 'run' }
  const others = [{ ...own, machine: 'other' }, { ...own, engine: 'claude' }, { ...own, native_id: '' },
    { ...own, native_id: 'different', managed_id: 'different' }]
  assert.equal(startedRow({ draft }, [own]), undefined)
  assert.equal(startedRow({ draft, result: { id: 'run' } }, others), undefined)
  assert.equal(startedRow({ draft, result: { id: 'run' } }, [...others, own]), own)
  assert.equal(startedRow({ draft, result: { native_id: 'native' } }, [...others, own]), own)
  assert.equal(startedRow({ draft, result: { native_id: 'different', id: 'run' } }, [own]), undefined)
})

test('the opening bubble stays through an empty transcript and clears on a visible prompt', () => {
  const { hasOpeningPrompt } = component('lib/startingSession.ts', {})
  assert.equal(hasOpeningPrompt(null), false)
  assert.equal(hasOpeningPrompt({ events: [] }), false)
  assert.equal(hasOpeningPrompt({ events: [{ type: 'usage' }, { type: 'user', text: ' ' }] }), false)
  assert.equal(hasOpeningPrompt({ events: [{ type: 'user', text: 'worker-normalized prompt' }] }), true)
  assert.equal(hasOpeningPrompt({ events: [{ type: 'user', parts: [{ type: 'image' }] }] }), true)
  assert.equal(hasOpeningPrompt({ events: [], previous_cursor: 22 }), true)
})

test('new drafts have direct generation controls while replies keep queue space', () => {
  const actions = new Map()
  const selected = []
  const { Composer } = component('components/Composer.tsx', {
    ...surfaces,
    'react-native': { ...web, Pressable: props => {
      actions.set(props.accessibilityLabel, props.onPress)
      return createElement(web.Pressable, props)
    } },
    '@/lib/composerDrafts': component('lib/composerDrafts.ts', {}),
    './DraftImages': { AddImages: () => null, DraftImages: () => null },
  })
  function render(props) {
    actions.clear()
    renderToStaticMarkup(createElement(Composer, {
      connection: () => true, modelLabel: 'model-a', effortLabel: '高',
      onPickSettings: key => selected.push(key), ...props,
    }))
  }
  render({ fast: 'inherited' })
  actions.get('选择模型，model-a')()
  actions.get('思考等级，高')()
  actions.get('速度模式，速度跟随 CLI')()
  assert.deepEqual(selected, ['model', 'effort', 'speed'])
  render({})
  assert.ok(![...actions.keys()].some(key => key?.includes('速度模式')))
  render({ session: 'existing', canQueue: true, fast: 'priority' })
  actions.get('生成设置，model-a，思考等级 高，Fast 已开启')()
  assert.equal(selected.at(-1), 'settings')
  assert.ok(actions.has('排队发送'))
  assert.ok(actions.has('插话'))
  render({ session: 'existing', canQueue: true, queueOnly: true, onStop: () => selected.push('stop') })
  assert.ok(actions.has('排队发送'))
  assert.ok(!actions.has('插话'))
  actions.get('停止本轮')()
  assert.equal(selected.at(-1), 'stop')
  assert.ok(!actions.has('思考等级，高'))
})

test('live image drafts steer on capable drivers and queue otherwise without losing the image', () => {
  const drafts = component('lib/composerDrafts.ts', {})
  const connection = () => true
  const images = [{ uri: 'file:///draft.png' }]
  const sent = []
  const { Composer } = component('components/Composer.tsx', {
    ...surfaces,
    'react-native': { ...web, Pressable: props => {
      if (props.accessibilityState?.busy === false && !props.disabled &&
          ['插话', '排队发送'].includes(props.accessibilityLabel)) props.onPress()
      return null
    } },
    '@/lib/composerDrafts': drafts,
    './DraftImages': { AddImages: () => null, DraftImages: () => null },
  })
  for (const canSteerImages of [true, false]) {
    drafts.saveComposerDraft(connection, 's', { text: '', images })
    renderToStaticMarkup(createElement(Composer, {
      connection, session: 's', canQueue: true, canSteerImages, sending: false,
      onSend: (text, queue, attachments) => { sent.push({ queue, attachments }); return Promise.resolve(true) },
    }))
  }
  assert.deepEqual(sent, [{ queue: false, attachments: images }, { queue: true, attachments: images }])
})

test('new chat speed selection preserves CLI inheritance as a distinct option', () => {
  const rows = []
  const changes = []
  const { ModelEffortSheets } = component('components/ModelEffortSheets.tsx', {
    ...surfaces, '@/lib/format': {},
    './Sheet': {
      Sheet: ({ children }) => children, SheetSection: ({ children }) => children,
      MenuRow: props => { rows.push(props); return null },
    },
  })
  renderToStaticMarkup(createElement(ModelEffortSheets, {
    picker: 'speed', models: [], efforts: [], speed: { value: 'default', onChange: value => changes.push(value) },
  }))
  assert.deepEqual(rows.map(row => row.selected), [false, true, false])
  rows.forEach(row => row.onPress())
  assert.deepEqual(changes, ['', 'default', 'priority'])
})

test('leaving the remote browser cancels the listing and ignores a late response', async () => {
  let cleanup, resolve, signal
  const updates = []
  const { RemoteDirectories } = component('components/RemoteDirectories.tsx', {
    ...surfaces,
    react: {
      useState: value => [value, next => updates.push(next)],
      useEffect: effect => { cleanup = effect() },
    },
    'react-native': { ...web, useWindowDimensions: () => ({ height: 640, width: 320 }), FlatList: () => null },
    '@/lib/auth': { useAuth: () => ({ token: 'test', isCurrentConnection: () => true }) },
    '@/lib/api': { api: { browseDirectories: (_gateway, _token, name, path, after, abort) => {
      assert.deepEqual([name, path, after], ['demo', '', ''])
      signal = abort
      return new Promise(done => { resolve = done })
    } } },
    '@/lib/directories': {}, './Sheet': {},
  })
  renderToStaticMarkup(createElement(RemoteDirectories, { machine: 'demo' }))
  cleanup()
  assert.equal(signal.aborted, true)
  resolve({ path: '', parent: '', entries: ['/demo'] })
  await new Promise(done => setImmediate(done))
  assert.deepEqual(updates, [])
})

test('board filters expose selected workspace and time and open their own menus', () => {
  const controls = []
  const { BoardFilters } = component('components/SessionNavigation.tsx', {
    ...surfaces, 'react-native': { ...web, Pressable: props => {
      controls.push(props)
      return createElement(web.Pressable, props)
    } },
  })
  const opened = []
  const html = renderToStaticMarkup(createElement(BoardFilters, {
    workspace: 'App', time: '近 1 周', open: id => opened.push(id), columns: true, toggle: () => opened.push('list'),
  }))
  assert.match(html, /筛选工作空间，App/)
  assert.match(html, /筛选更新时间，近 1 周/)
  controls.forEach(button => button.onPress())
  assert.match(html, /切换为列表/)
  assert.deepEqual(opened, ['workspace', 'time', 'list'])
  const initial = renderToStaticMarkup(createElement(BoardFilters))
  assert.match(initial, /全部工作空间/)
  assert.match(initial, /不限时间/)
})

test('usage shows trends and marks partial and missing estimates separately', () => {
  const usage = component('lib/usage.ts', {})
  const { UsageReport } = component('components/UsagePanel.tsx', {
    ...surfaces, '@/lib/usage': usage, '@/lib/auth': {}, '@/lib/api': {}, '@/lib/format': component('lib/format.ts', {}),
  })
  const now = new Date(2026, 0, 1, 12)
  const row = { time: now.toISOString(), calls: 2, input: 120, output: 30, model: 'unknown' }
  const render = rows => renderToStaticMarkup(createElement(UsageReport, { rows, range: usage.usageWindow(7, now) }))
  const mixed = render([row, { ...row, model: 'priced', priced: true, cost_usd: 2 }])
  assert.match(mixed, /每日趋势/)
  assert.match(mixed, /≥ \$2.00/)
  assert.match(mixed, /部分模型未定价/)
  assert.match(mixed, /工作空间/)
  const legacy = render([row])
  assert.match(legacy, /网关未提供价格/)
  assert.doesNotMatch(legacy, /\$0/)
})

test('sheet keeps the close actions and suppresses motion when the system requests it', () => {
  for (const reduceMotion of [false, true]) {
    let modal, close, closed = 0
    const { Sheet } = component('components/Sheet.tsx', {
      ...surfaces,
      'react-native': { ...web,
        Modal: props => { modal = props; return props.children },
        Pressable: props => { if (props.accessibilityLabel === '关闭') close = props.onPress; return null },
      },
      'react-native-safe-area-context': { useSafeAreaInsets: () => ({ bottom: 8 }) },
      'react-native-svg': { __esModule: true, default: () => null, Rect: 'rect', Defs: 'defs', Stop: 'stop', LinearGradient: 'linearGradient' },
      '@/lib/theme': { useTheme: () => ({ c: theme.paletteFor('dark'), reduceMotion }) },
    })
    const html = renderToStaticMarkup(createElement(Sheet, { title: '筛选', visible: true, onClose: () => { closed++ } }))
    assert.equal(modal.animationType, reduceMotion ? 'none' : 'fade')
    assert.equal(html.includes('translateY(36px)'), !reduceMotion)
    modal.onRequestClose()
    close()
    assert.equal(closed, 2)
  }
})

test('closing usage or changing connections discards late usage rows', async () => {
  for (const action of ['close', 'switch', 'success']) {
    let cleanup, resolve, signal, active = true
    const updates = []
    const { UsagePanel } = component('components/UsagePanel.tsx', {
      ...surfaces,
      react: {
        useState: value => [typeof value === 'function' ? value() : value, next => updates.push(next)],
        useEffect: effect => { cleanup = effect() },
      },
      '@/lib/auth': { useAuth: () => ({ isCurrentConnection: () => active }) },
      '@/lib/usage': component('lib/usage.ts', {}), '@/lib/format': component('lib/format.ts', {}),
      '@/lib/api': { api: { usage: (_gateway, _token, from, to, abort) => {
        assert.ok(from < to)
        signal = abort
        return new Promise(done => { resolve = done })
      } } },
    })
    renderToStaticMarkup(createElement(UsagePanel))
    if (action === 'close') cleanup()
    if (action === 'switch') active = false
    const rows = [{ time: new Date().toISOString(), model: 'test', calls: 1 }]
    resolve(rows)
    await new Promise(done => setImmediate(done))
    assert.equal(signal.aborted, action === 'close')
    assert.deepEqual(updates, action === 'success' ? [rows] : [])
    cleanup()
  }
})

test('a terminal replaces the sheet contents in the same modal and back still closes it', () => {
  let modal
  const { Sheet } = component('components/Sheet.tsx', {
    ...surfaces,
    'react-native': { ...web, Modal: props => { modal = props; return props.children } },
    'react-native-safe-area-context': { useSafeAreaInsets: () => ({ bottom: 8 }) },
    'react-native-svg': {},
  })
  const close = () => {}
  const html = renderToStaticMarkup(createElement(Sheet, {
    visible: true, page: 'terminal', fullScreen: true, title: 'menu', onClose: close,
  }, createElement(web.Text, null, 'terminal')))
  assert.match(html, /terminal/)
  assert.doesNotMatch(html, /menu/)
  assert.equal(modal.onRequestClose, close)
})

// Drive the same responder used by the native full-screen image layer.
function imageViewer(os, embedded = false, reduceMotion = false) {
  let responder, layout, zoomIn
  const log = []
  const box = props => {
    if (props.onLayout) layout = props.onLayout
    if (props.accessibilityLabel === '放大') zoomIn = props.onPress
    return props.children
  }
  const native = {
    ...web, Platform: { OS: os }, View: box, Pressable: box, Modal: box,
    PanResponder: { create: config => { responder = config; return { panHandlers: {} } } },
    Animated: {
      View: box,
      Value: class {
        setValue(y) { log.push(y) }
        interpolate() { return 1 }
      },
      spring: (_, { toValue }) => ({ start: () => log.push('spring:' + toValue) }),
    },
  }
  const mocks = {
    ...surfaces, 'react-native': native, '@/lib/theme': { useTheme: () => ({ reduceMotion }) },
    '@/lib/imageZoom': component('lib/imageZoom.ts', {}),
    'react-native-safe-area-context': { useSafeAreaInsets: () => ({ top: 0, bottom: 0 }) },
  }
  const { ImageLightbox } = component('components/ImageLightbox.tsx', {
    ...mocks, './ZoomableImage': component('components/ZoomableImage.tsx', mocks),
  })
  renderToStaticMarkup(createElement(ImageLightbox, {
    title: 'preview', uri: 'file:///test.png', embedded, onClose: () => log.push('close'),
    onBack: embedded ? () => log.push('back') : undefined,
  }))
  layout({ nativeEvent: { layout: { width: 400, height: 800 } } })
  const event = (...points) => ({
    nativeEvent: { timestamp: 1000, touches: points.map(([x, y]) => ({ pageX: x, pageY: y, locationX: x, locationY: y })) },
  })
  return {
    log, zoomIn,
    start: () => responder.onPanResponderGrant(event([100, 200])),
    move: (dy, dx = 0) => responder.onPanResponderMove(event([100 + dx, 200 + dy])),
    secondFinger: () => responder.onPanResponderStart(event([100, 260], [190, 260])),
    release: (dy, vy = 0, delay = 10) => {
      const end = event()
      end.nativeEvent.timestamp += delay
      responder.onPanResponderRelease(end, { dx: 0, dy, vy })
    },
    cancel: () => responder.onPanResponderTerminate(),
  }
}

test('dragging an image tracks the finger, rebounds on cancellation and exits one level on release', () => {
  const draft = imageViewer('ios')
  draft.start()
  draft.move(70)
  draft.release(70)
  draft.start()
  draft.move(200)
  draft.cancel()
  draft.start()
  draft.move(150)
  draft.release(150)
  assert.deepEqual(draft.log, [70, 'spring:0', 200, 'spring:0', 150, 'close'])
  const result = imageViewer('android', true, true)
  result.start()
  result.move(15)
  result.release(15, 2)
  result.start()
  result.move(50)
  result.release(50, 1, 400)
  result.start()
  result.move(50)
  result.release(50, 1)
  assert.deepEqual(result.log, [15, 0, 50, 0, 50, 'back'])
})

test('pinch, zoomed pan, nonvertical gestures and web never swipe away a preview', () => {
  const viewer = imageViewer('ios')
  viewer.start()
  viewer.move(60)
  viewer.secondFinger()
  viewer.move(90)
  viewer.move(300)
  viewer.release(300)
  assert.deepEqual(viewer.log, [60, 0])
  viewer.start()
  viewer.move(10, 80)
  viewer.move(250)
  viewer.release(250)
  viewer.start()
  viewer.move(-120)
  viewer.release(-120)
  viewer.zoomIn()
  viewer.start()
  viewer.move(250)
  viewer.release(250)
  assert.deepEqual(viewer.log, [60, 0])
  const browser = imageViewer('web')
  browser.start()
  browser.move(200)
  browser.release(200)
  assert.deepEqual(browser.log, [])
})

test('the image viewer embeds in results but owns a modal for drafts and conversation images', () => {
  const modals = []
  const { ImageLightbox } = component('components/ImageLightbox.tsx', {
    ...surfaces, './ZoomableImage': {},
    'react-native': { ...web, Modal: props => { modals.push(props); return props.children } },
    'react-native-safe-area-context': { useSafeAreaInsets: () => ({ top: 0, bottom: 0 }) },
  })
  const onClose = () => {}
  for (const embedded of [true, false]) {
    renderToStaticMarkup(createElement(ImageLightbox, { title: 'preview', onClose, embedded }))
    assert.equal(modals.length, embedded ? 0 : 1)
  }
  assert.equal(modals[0].onRequestClose, onClose)
})

test('dispatch clears the old draft, keeps the field editable, and a delayed receipt preserves the next draft', async () => {
  const drafts = component('lib/composerDrafts.ts', {})
  const connection = () => true
  const session = 'phone'
  drafts.saveComposerDraft(connection, session, { text: 'first', images: [] })
  let input, send, resolve
  const receipt = new Promise(done => { resolve = done })
  const { Composer } = component('components/Composer.tsx', {
    ...surfaces, '@/lib/composerDrafts': drafts,
    './DraftImages': { AddImages: () => null, DraftImages: () => null },
    'react-native': { ...web,
      TextInput: props => { input = props; return null },
      Pressable: props => { if (props.accessibilityLabel === '发送') send = props; return props.children },
    },
  })
  function render(posting) {
    renderToStaticMarkup(createElement(Composer, {
      session, connection, posting, sending: posting,
      onSend: (text, queue, images, dispatch) => {
        assert.equal(text, 'first')
        dispatch()
        return receipt
      },
    }))
  }
  render(false)
  send.onPress()
  render(true)
  assert.equal(input.value, '')
  assert.equal(input.editable, true)
  assert.equal(send.disabled, true)
  assert.equal(send.accessibilityState.busy, false)
  input.onChangeText('second')
  resolve(true)
  await receipt
  render(false)
  assert.equal(input.value, 'second')
  assert.equal(send.disabled, false)
})

test('assistant templates keep drafts local, then submit only the chosen role', async () => {
  const catalog = require('../../../shared/assistantprompts/templates.json')
  const requests = [], hooks = [], actions = new Map()
  let cursor, focus, name, prompt
  const { AssistantPanel } = component('components/AssistantPanel.tsx', {
    ...surfaces,
    react: {
      ...require('react'),
      useState(initial) {
        const slot = cursor++
        if (!(slot in hooks)) hooks[slot] = initial
        return [hooks[slot], next => { hooks[slot] = typeof next === 'function' ? next(hooks[slot]) : next }]
      },
    },
    'react-native': { ...web,
      Pressable: props => {
        if (!props.disabled) actions.set(props.accessibilityLabel ?? props.children.props.children, props.onPress)
        return null
      },
      TextInput: props => {
        if (props.multiline) prompt = props
        if (props.accessibilityLabel === '助理名称') name = props
        return null
      },
      FlatList: () => null,
    },
    expo: { uuid: { v4: () => 'create-1' } },
    'expo-router': { useFocusEffect(fn) { focus = fn } },
    'react-native-safe-area-context': { SafeAreaView: web.View },
    '@/components/ResultMedia': {}, '@/lib/completions': {}, '@/lib/assistantPresentation': {},
    '@/lib/completionDevice': {notificationScope: () => 'alice'}, '@/lib/assistantAlerts': {},
    '@/lib/storage': { readSecret: async () => 'host-mini', writeSecret: async () => {} },
    './Sheet': {Sheet: () => null, SheetSection: () => null, MenuRow: () => null},
    './AssistantBack': { AssistantBack: web.View },
    './AssistantAvatar': { AvatarPicker: () => null, randomAvatar: () => 17 },
    '../../../../shared/assistantprompts/templates.json': catalog,
    '@/lib/api': { api: { async assistant(_gateway, _token, req) {
      requests.push(req)
      const host = {id:'host-mini',machine:'Mini',ready:true,model:'k3'}
      if (req.op === 'hosts') return { hosts: [host] }
      if (req.op === 'directories') return { host, directory: { path: '/projects', parent:'', entries:[] } }
      return { host, enabled: true, threads: [], messages: [] }
    } } },
  })
  function render() {
    actions.clear()
    cursor = 0
    return renderToStaticMarkup(createElement(AssistantPanel, { gateway: 'test', token: 'test', dock: createElement(web.View) }))
  }
  render()
  const stop = focus()
  await new Promise(resolve => setImmediate(resolve))
  stop()
  render()
  actions.get('创建助理')()
  render()
  assert.equal(prompt.value, '')
  actions.get('会话跟进')()
  assert.match(render(), /创建后可以说/)
  assert.equal(name.value, '会话跟进助理')
  name.onChangeText('小助手')
  prompt.onChangeText('仅关注发布')
  render()
  actions.get('完成提醒')()
  render()
  assert.match(prompt.value, /忽略中间进度/)
  actions.get('会话跟进')()
  render()
  assert.equal(name.value, '小助手')
  assert.equal(prompt.value, '仅关注发布')
  assert.deepEqual(requests.map(r => r.op), ['hosts','list'])
  actions.get('浏览目录')()
  await new Promise(resolve => setImmediate(resolve))
  render()
  actions.get('使用此目录')()
  render()
  actions.get('创建')()
  assert.deepEqual(requests[3], { op: 'create', host_id:'host-mini', cwd:'/projects', text: '小助手', avatar: 17, id: 'create-1', profile: { file: 'agent.md', body: '仅关注发布' } })
})

test('only unresolved owned actions show choices and submit selected labels, not chat messages', () => {
  const buttons = new Map()
  const replies = []
  const hooks = []
  let cursor
  const { AgentActions, pendingActions } = component('components/AgentActions.tsx', {
    ...surfaces,
    'react-native': {
      ...web, ScrollView: 'div', Text: 'span', View: 'div',
      Pressable: props => { buttons.set(props.children.props.children, props); return props.children },
    },
    react: {
      useState(initial) {
        const index = cursor++
        if (!(index in hooks)) hooks[index] = typeof initial === 'function' ? initial() : initial
        return [hooks[index], value => { hooks[index] = typeof value === 'function' ? value(hooks[index]) : value }]
      },
    },
    '@/lib/haptics': { hapticSuccess: () => {} },
    '@/lib/api': { api: { replyAction: async (...args) => replies.push(args) } },
  })
  const input = { id: 'ask', kind: 'input', questions: [{ id: 'q', question: '选择', multiSelect: true,
    options: [{ label: 'A' }, { label: 'B' }] }] }
  const ask = { type: 'notice', kind: 'agent_action', turn_id: 't', call_id: 'ask', input }
  const permission = { ...ask, call_id: 'cmd', input: { id: 'cmd', kind: 'command', decisions: ['accept', 'decline'] } }
  const resolved = { ...permission, kind: 'agent_action_resolved' }
  assert.equal(pendingActions([ask, permission]).reason, 'approval_required')
  assert.equal(pendingActions([ask, permission, resolved]).reason, 'input_required')
  assert.equal(pendingActions([permission, resolved]).reason, '')
  assert.equal(pendingActions([permission, { type: 'user', turn_id: 'new' }]).reason, undefined)
  const render = (...events) => {
    cursor = 0
    buttons.clear()
    return renderToStaticMarkup(createElement(AgentActions, { actions: pendingActions(events).items, session: 's' }))
  }
  const body = '正文\n'.repeat(2400) + '最后一行'
  const write = { ...permission, input: { ...permission.input, kind: 'files', command: body,
    reason: '/repo/article.md', write: { path: '/repo/article.md', overwrite: true } } }
  const compact = render(write)
  assert.match(compact, /允许覆盖文件/)
  assert.equal(compact.split('/repo/article.md').length, 2)
  assert.doesNotMatch(compact, /最后一行/)
  buttons.get('查看完整内容').onPress()
  assert.match(render(write), /最后一行/)
  buttons.get('收起内容').onPress()
  assert.doesNotMatch(render(write), /最后一行/)
  assert.equal(replies.length, 0)
  hooks.length = 0
  assert.equal(render({ ...ask, imported: true }), '')
  assert.equal(render(ask, { ...ask, kind: 'agent_action_resolved' }), '')
  assert.equal(render(ask, { type: 'user', turn_id: 'next' }), '')
  assert.match(render(ask, permission), /可多选/)
  assert.equal(buttons.get('提交回答').disabled, true)
  buttons.get('A').onPress()
  render(ask, permission)
  buttons.get('B').onPress()
  render(ask, permission)
  assert.equal(buttons.get('提交回答').disabled, false)
  buttons.get('提交回答').onPress()
  buttons.get('拒绝').onPress()
  assert.deepEqual(replies.map(args => args.slice(2)), [
    ['s', 't', 'ask', { answers: { q: '' }, choices: { q: ['A', 'B'] } }],
    ['s', 't', 'cmd', { decision: 'decline' }],
  ])
})

test('selecting text freezes a single selectable message across streaming updates', () => {
  let frozen, selected
  const buttons = new Map()
  const { MessageActions } = component('components/CopyText.tsx', {
    ...surfaces,
    react: { useState: () => [frozen, value => { frozen = value }] },
    'expo-clipboard': {},
    'react-native': {
      ...web, Modal: 'div', View: 'div', ScrollView: 'div',
      Text: props => { if (props.selectable) selected = props.children; return props.children },
      Pressable: props => { if (!props.accessibilityLabel) buttons.set(props.children.props.children, props.onPress); return null },
    },
  })
  const value = '第一段\n\n第二段'
  const render = text => renderToStaticMarkup(createElement(MessageActions, { text, label: '复制回复' }))
  render(value)
  buttons.get('选择文本')()
  render(value + '\n第三段')
  assert.equal(selected, value)
  buttons.get('完成')()
  assert.equal(frozen, '')
})

test('tapping a watch card opens the same-machine managed session, including from a notification', async () => {
  const { createContext } = require('react')
  const contexts = { SessionLinkContext: createContext(null), WatchTargets: createContext(new Map()) }
  const turns = await import('../src/lib/turns.ts')
  const origin = { machine: 'mac', engine: 'codex', native_id: 'listener' }
  const destination = { machine: 'mac', engine: 'claude', native_id: 'worker', managed_id: 'target', title: '整理日志' }
  let press, navigation
  const { SessionLinks } = component('components/SessionLinks.tsx', {
    ...surfaces,
    'expo-router': { router: { push(value) { navigation = value } }, useFocusEffect() {} },
    '@/lib/api': { refOf: s => [s.machine, s.engine, s.native_id].join(':') },
    '@/lib/auth': { useAuth: () => ({ isCurrentConnection: () => true }) },
    '@/lib/gatewayStream': { useGatewayFeed: () => ({ list: { sessions: [
      { ...destination, machine: 'remote', title: 'wrong' }, destination,
    ] } }) },
    '@/lib/fileLinkContext': contexts,
  })
  const { TurnRow } = component('components/TurnView.tsx', {
    ...surfaces, 'react-native': { ...web, Pressable: props => {
      if (props.accessibilityHint === '打开被监听的会话') press = props.onPress
      return props.children
    } },
    '@/lib/conversationPaging': {}, '@/lib/polling': { useSingleFlight() {} },
    '../../../../shared/conversation-summary.ts': {}, '@/lib/turnDetail': {}, '@/lib/format': component('lib/format.ts', {}), '@/lib/turns': turns,
    '@/lib/fileLinkContext': contexts, '@/lib/fileLinks': {}, '@/lib/promptDisplay': {},
    './CopyText': {}, './ResultMedia': {}, './TurnResults': {}, './DraftImages': {}, './MarkdownView': {},
  })
  const turn = { key: 'id:watch', events: [], blocks: [{ kind: 'watch', time: '', watch: {
    session: 'target', turn: 'abc', status: 'failed', error: 'fixture failure',
  } }] }
  const html = renderToStaticMarkup(createElement(SessionLinks, { origin }, createElement(TurnRow, { turn })))
  assert.match(html, /整理日志/)
  assert.match(html, /失败/)
  assert.match(html, /fixture failure/)
  await press()
  assert.deepEqual(navigation, { pathname: '/session', params: { machine: 'mac', engine: 'claude', native_id: 'worker', title: '整理日志' } })
})
