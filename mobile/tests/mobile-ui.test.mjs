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
const engines = ['agy', 'claude', 'codex', 'grok', 'pi']
const surfaces = {
  ...Object.fromEntries(engines.map(id => [`../../assets/engines/${id}.png`, { uri: `/engines/${id}.png` }])),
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
  assert.match(normal, /运行中，4 条会话/)
  assert.doesNotMatch(normal, />(待回答|运行中)</)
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
    rowKey: 'session:example', unread: true, childCount: 3, followed: true,
    onFollow: () => {}, onToggle: () => {}, onPress: () => {}, onReveal: () => {},
    session: {
      status: 'incomplete', incomplete_reason: 'input_required', pin: { value: true },
      native_id: 'child', parent_thread_id: 'parent', machine: 'demo', title: 'answer', engine: 'codex',
    },
  }))
  assert.match(row, /打开子 Agent answer，待回答，已置顶，未读，demo，codex/)
  assert.doesNotMatch(row, />待回答</)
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

function pagerFixture() {
  const { useConversationPager } = component('lib/useConversationPager.ts', { './conversationPaging': paging })
  const calls = []
  const atBottomRef = { current: true }
  const userMovedRef = { current: false }
  const turns = Array.from({ length: 24 }, (_, i) => ({ key: 'turn-' + i }))
  const list = {
    props: { data: turns },
    scrollToOffset: ({ offset }) => calls.push(offset),
    scrollToIndex: ({ index }) => calls.push('turn-' + index),
  }
  let pager
  function Probe() {
    pager = useConversationPager({
      listRef: { current: list }, turns, userMovedRef, atBottomRef, view: 'default',
      setNewAt: () => {}, hasOlder: true, olderError: '', loadOlder: async () => calls.push('older'),
    })
    return null
  }
  renderToStaticMarkup(createElement(Probe))
  const layout = height => pager.listProps.onLayout({ nativeEvent: { layout: { height } } })
  const content = height => pager.listProps.onContentSizeChange(390, height)
  layout(600)
  content(2600)
  return { ...pager, atBottomRef, calls, layout, content }
}

test('paging accumulates taps, preserves reading position during streaming and adapts to keyboard height', () => {
  const { controls, calls, layout, content, atBottomRef } = pagerFixture()
  controls.onPage(-1)
  controls.onPage(-1)
  assert.deepEqual(calls, [2000, 1464, 928])
  assert.equal(atBottomRef.current, false)
  content(2800)
  layout(300)
  controls.onPage(1)
  assert.deepEqual(calls, [2000, 1464, 928, 1183])
  controls.onLatest()
  assert.equal(calls.at(-1), 2500)
  assert.equal(atBottomRef.current, true)
  controls.onPage(-1)
  controls.onPage(1)
  assert.equal(calls.at(-1), 2500)
  assert.equal(atBottomRef.current, true)
})

test('paging stops at the top and asks for older messages without going past the loaded range', () => {
  const { controls, listProps, calls } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScroll({ nativeEvent: {
    contentOffset: { y: 180 }, contentSize: { height: 2600 }, layoutMeasurement: { height: 600 },
  } })
  controls.onPage(-1)
  controls.onPage(-1)
  assert.deepEqual(calls, [2000, 0, 'older'])
  controls.onTurn(24)
  assert.equal(calls.at(-1), 'older')
})

test('an unmeasured turn gets a bounded retry which a new drag cancels', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { controls, listProps, calls } = pagerFixture()
  const failed = { index: 15, averageItemLength: 100 }
  controls.onTurn(15)
  listProps.onScrollToIndexFailed(failed)
  t.mock.timers.tick(200)
  assert.deepEqual(calls, [2000, 'turn-15', 1500, 'turn-15'])
  controls.onTurn(15)
  listProps.onScrollToIndexFailed(failed)
  listProps.onScrollBeginDrag()
  t.mock.timers.tick(200)
  assert.equal(calls.at(-1), 1500)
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
