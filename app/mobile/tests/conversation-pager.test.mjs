import assert from 'node:assert/strict'
import test from 'node:test'
import { createElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { component } from './component.mjs'

const paging = component('lib/conversationPaging.ts', {})

function pagerFixture(contentFirst = false, firstTurn = 0, hasOlder = true) {
  const { useConversationPager } = component('lib/useConversationPager.ts', { './conversationPaging': paging })
  const calls = []
  const atBottomRef = { current: true }
  const userMovedRef = { current: false }
  const turns = Array.from({ length: 24 }, (_, i) => ({ key: 'turn-' + i, blocks: [{ kind: 'user' }] }))
  const list = {
    props: { data: turns },
    scrollToOffset: ({ offset }) => calls.push(offset),
    scrollToIndex: ({ index }) => calls.push('turn-' + index),
  }
  let pager
  function Probe() {
    pager = useConversationPager({
      listRef: { current: list }, turns, firstTurn, before: 50, userMovedRef, atBottomRef, view: 'default',
      setNewAt: () => {}, hasOlder, olderError: '', loadOlder: async () => calls.push('older'),
    })
    return null
  }
  renderToStaticMarkup(createElement(Probe))
  const layout = height => pager.listProps.onLayout({ nativeEvent: { layout: { height } } })
  const content = height => pager.listProps.onContentSizeChange(390, height)
  if (contentFirst) content(2600)
  layout(600)
  if (!contentFirst) content(2600)
  return { ...pager, atBottomRef, calls, layout, content, list }
}

function scrollEvent(y, height = 600, content = 2600) {
  return { nativeEvent: {
    contentOffset: { y }, contentSize: { height: content }, layoutMeasurement: { height },
  } }
}

test('opening a conversation follows the measured end through cached and live layout passes', () => {
  for (const contentFirst of [false, true]) {
    const { calls, content, layout, listProps } = pagerFixture(contentFirst)
    assert.ok(listProps.scrollEventThrottle <= 16)
    assert.deepEqual(calls, [2000])
    content(4350)
    layout(540)
    content(4510)
    assert.equal(calls.at(-1), 3970)
  }
})

test('keyboard resize arriving via scroll first keeps the last reply above multiline input', () => {
  const { listProps, layout, content, calls, atBottomRef } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScroll(scrollEvent(1600))
  listProps.onScrollEndDrag(scrollEvent(2000))
  listProps.onScroll(scrollEvent(2000, 300))
  layout(300)
  assert.equal(atBottomRef.current, true)
  assert.equal(calls.at(-1), 2300)
  layout(228)
  assert.equal(calls.at(-1), 2372)
  content(2700)
  assert.equal(calls.at(-1), 2472)
  layout(600)
  assert.equal(calls.at(-1), 2100)
})

test('a throttled final scroll is recovered on drag or momentum end before typing', () => {
  for (const end of ['onScrollEndDrag', 'onMomentumScrollEnd']) {
    const { listProps, layout, calls } = pagerFixture()
    listProps.onScrollBeginDrag()
    listProps.onScroll(scrollEvent(1720))
    listProps[end](scrollEvent(2000))
    layout(300)
    assert.equal(calls.at(-1), 2300)
  }
})

test('reading history survives keyboard resize and a new reply until returning to latest', () => {
  const { listProps, layout, content, calls, controls } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScrollEndDrag(scrollEvent(1450))
  listProps.onScroll(scrollEvent(1450, 300))
  layout(300)
  content(2750)
  assert.deepEqual(calls, [2000])
  controls.onLatest()
  assert.equal(calls.at(-1), 2450)
})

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

test('a missed initial scroll retries the final measured offset only until the reader takes over', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { listProps, calls, content } = pagerFixture()
  content(3800)
  listProps.onScroll(scrollEvent(2000, 600, 3800))
  t.mock.timers.tick(250)
  assert.deepEqual(calls, [2000, 3200, 3200])
  content(4200)
  listProps.onScrollBeginDrag()
  listProps.onScroll(scrollEvent(2500, 600, 4200))
  t.mock.timers.tick(500)
  assert.deepEqual(calls, [2000, 3200, 3200, 3600])
})

test('streaming during the first few pixels of a drag cannot pull the reader back', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { listProps, content, calls, atBottomRef } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScroll(scrollEvent(1980))
  content(2620)
  listProps.onScrollEndDrag(scrollEvent(1500, 600, 2620))
  t.mock.timers.tick(300)
  assert.equal(atBottomRef.current, false)
  assert.deepEqual(calls, [2000])
})

test('a fling keeps control until its final position is known', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { listProps, content, calls, atBottomRef } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScrollEndDrag(scrollEvent(1980))
  listProps.onMomentumScrollBegin()
  content(2620)
  listProps.onMomentumScrollEnd(scrollEvent(1500, 600, 2620))
  t.mock.timers.tick(300)
  assert.equal(atBottomRef.current, false)
  assert.deepEqual(calls, [2000])
})

test('keyboard changes follow once without a delayed second scroll or a duplicate layout pass', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { calls, layout, content } = pagerFixture()
  layout(300)
  layout(300)
  content(2600)
  t.mock.timers.tick(300)
  assert.deepEqual(calls, [2000, 2300])
  layout(600)
  t.mock.timers.tick(300)
  assert.deepEqual(calls, [2000, 2300, 2000])
})

test('resizing while reading near the top does not request older history', () => {
  const { calls, listProps, layout } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScrollEndDrag(scrollEvent(80))
  calls.length = 0
  layout(300)
  listProps.onScroll(scrollEvent(80, 300))
  assert.deepEqual(calls, [])
})

test('outgoing bubble follows from history immediately and a later drag takes control', () => {
  const { listProps, content, calls, onOutgoing } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScrollEndDrag(scrollEvent(1300))
  onOutgoing()
  content(2700)
  assert.deepEqual(calls, [2000, 2100])
  listProps.onScrollBeginDrag()
  listProps.onScrollEndDrag(scrollEvent(1200, 600, 2700))
  content(2800)
  assert.deepEqual(calls, [2000, 2100])
})

test('history prepend keeps the requested turn and a stale failure cannot hijack a page', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { controls, listProps, calls, list } = pagerFixture()
  const failure = { index: 8, averageItemLength: 80 }
  controls.onTurn(8)
  listProps.onScrollToIndexFailed(failure)
  list.props.data = [{ key: 'earlier' }, ...list.props.data]
  t.mock.timers.tick(140)
  assert.equal(calls.at(-1), 'turn-9')
  controls.onTurn(0)
  listProps.onScroll(scrollEvent(0))
  listProps.onScrollToIndexFailed(failure)
  t.mock.timers.tick(300)
  assert.equal(calls.at(-1), 0)
  assert.ok(!calls.includes('older'))
})

test('a confirmed scroll never repeats on the next layout batch', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { calls, listProps } = pagerFixture()
  listProps.onScroll(scrollEvent(2000))
  t.mock.timers.tick(300)
  assert.deepEqual(calls, [2000])
})

const frame = top => ({ getBoundingClientRect: () => ({ top, height: 60 }) })

test('holding up finds the preceding user bubble inside a long turn, including image steers', () => {
  const { controls, viewport, promptRefs, calls, list, atBottomRef } = pagerFixture(false, 2)
  list.props.data[2].blocks.push({ kind: 'assistant' }, { kind: 'user', parts: [{ type: 'image' }] }, { kind: 'assistant' })
  viewport.current = frame(120)
  promptRefs.set('0:turn-2', frame(-880))
  promptRefs.set('1:turn-2', frame(-80))
  controls.onPreviousInput()
  assert.equal(atBottomRef.current, false)
  assert.equal(calls.at(-1), 1792)
  promptRefs.set('0:turn-2', frame(-672))
  promptRefs.set('1:turn-2', frame(128))
  controls.onPreviousInput()
  assert.equal(calls.at(-1), 992)
  controls.onLatest()
  assert.equal(calls.at(-1), 2000)
})

test('holding up skips reply-only turns and aligns the last input once a virtualized row mounts', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { controls, viewport, promptRefs, calls, list, listProps } = pagerFixture(false, 4)
  viewport.current = frame(80)
  promptRefs.set('0:turn-4', frame(88))
  list.props.data[3].blocks = [{ kind: 'assistant' }]
  list.props.data[2].blocks.push({ kind: 'user' })
  controls.onPreviousInput()
  assert.equal(calls.at(-1), 'turn-2')
  listProps.onScroll(scrollEvent(600))
  promptRefs.set('1:turn-2', frame(320))
  t.mock.timers.tick(600)
  assert.equal(calls.at(-1), 832)
})

test('a new drag cancels pending input alignment and the oldest visible input requests history', t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const { controls, viewport, promptRefs, calls, listProps } = pagerFixture(false, 1)
  viewport.current = frame(0)
  controls.onPreviousInput()
  listProps.onScrollBeginDrag()
  promptRefs.set('0:turn-0', frame(90))
  t.mock.timers.tick(700)
  assert.deepEqual(calls, [2000, 'turn-0'])
  const oldest = pagerFixture()
  oldest.viewport.current = frame(0)
  oldest.promptRefs.set('0:turn-0', frame(8))
  oldest.controls.onPreviousInput()
  assert.equal(oldest.calls.at(-1), 'older')
})

test('a delayed scroll from the last page cannot undo rapid taps or resume following', () => {
  const { controls, listProps, calls, content, atBottomRef } = pagerFixture()
  controls.onPage(-1)
  controls.onPage(-1)
  listProps.onScroll(scrollEvent(1464))
  controls.onPage(-1)
  assert.equal(calls.at(-1), 392)
  listProps.onScroll(scrollEvent(2000))
  content(2800)
  assert.equal(atBottomRef.current, false)
  assert.equal(calls.at(-1), 392)
})

test('paging uses the native reading position after older rows push the viewport down', () => {
  const { controls, listProps, calls, content, list } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScrollEndDrag(scrollEvent(0))
  content(5600)
  // Native anchoring compensated for the prepend before the JS scroll event.
  list.getNativeScrollRef = () => ({ scrollTop: 3000 })
  controls.onPage(-1)
  assert.equal(calls.at(-1), 2464)
  controls.onPage(-1)
  assert.equal(calls.at(-1), 1928)
  listProps.onScrollBeginDrag()
  listProps.onScrollEndDrag(scrollEvent(5000, 600, 5600))
  content(5800)
  assert.equal(calls.at(-1), 5200)
})

test('a temporary shrink while paging cannot pull the reader to the end on reflow', () => {
  const { controls, listProps, calls, content, atBottomRef } = pagerFixture(false, 0, false)
  controls.onPage(-1)
  listProps.onScroll(scrollEvent(1464))
  content(2100)
  listProps.onScroll(scrollEvent(1464, 600, 2100))
  assert.equal(atBottomRef.current, false)
  content(540)
  listProps.onScroll(scrollEvent(0, 600, 540))
  content(4200)
  assert.equal(atBottomRef.current, false)
  assert.deepEqual(calls, [2000, 1464])
})

test('long press across event pages prefers earlier inputs in the same turn over older turns or a new steer', () => {
  const older = { key: 'older', blocks: [{ kind: 'user', position: 3 }] }
  const same = { key: 'current', blocks: [
    { kind: 'user', position: 4 }, { kind: 'user', position: 8 }, { kind: 'assistant' }, { kind: 'user', position: 42 },
  ] }
  assert.equal(paging.previousPageInput([older, same], 'current', 15).key, '1:current')
  assert.equal(paging.previousPageInput([same], 'current', 8).key, '0:current')
  assert.equal(paging.previousPageInput([older, same], 'current', 4).key, '0:older')
  assert.equal(paging.previousPageInput([same], 'current', 4), undefined)
  assert.equal(paging.previousPageInput([older], 'current', 15), undefined)
})

test('paging within half a screen of older history preloads it without moving the reader again', () => {
  const { controls, listProps, calls, atBottomRef } = pagerFixture()
  listProps.onScrollBeginDrag()
  listProps.onScrollEndDrag(scrollEvent(750))
  controls.onPage(-1)
  assert.deepEqual(calls, [2000, 214, 'older'])
  assert.equal(atBottomRef.current, false)
})
