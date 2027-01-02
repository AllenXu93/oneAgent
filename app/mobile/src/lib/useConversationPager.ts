import { useLayoutEffect, useRef, useState, type RefObject } from 'react'
import type { FlatList, LayoutChangeEvent, NativeScrollEvent, NativeSyntheticEvent, ViewInstance } from 'react-native'

import { maxPagerHeight, pagerButtonsHeight, pageOffset, previousInput, previousPageInput, type PagerTurn } from './conversationPaging'

interface Options<Item> {
  listRef: RefObject<FlatList<Item> | null>
  turns: readonly PagerTurn[]
  firstTurn: number
  before: number
  view: string
  atBottomRef: RefObject<boolean>
  userMovedRef: RefObject<boolean>
  hasOlder: boolean
  olderError: string
  loadOlder: () => Promise<void>
  setNewAt: (value: null) => void
}

export function useConversationPager<Item extends { key: string }>({
  listRef, turns, view, firstTurn, before, atBottomRef, userMovedRef, hasOlder, olderError, loadOlder, setNewAt,
}: Options<Item>) {
  const position = useRef({ offset: 0, content: 0, height: 0 })
  const [height, setHeight] = useState(0)
  const [overflow, setOverflow] = useState(false)
  const [atStart, setAtStart] = useState(true)
  const [showJump, setShowJump] = useState(false)
  const dragging = useRef(false)
  const awaitingPage = useRef(false)
  const retry = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const target = useRef<{ key: string; attempts: number } | null>(null)
  const viewport = useRef<ViewInstance>(null)
  const [promptRefs] = useState(() => new Map<string, ViewInstance>())
  const pendingHistory = useRef<{ before: number; firstKey: string; firstPosition?: number } | null>(null)
  const align = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)

  function cancelJump() {
    dragging.current = false
    awaitingPage.current = false
    clearTimeout(retry.current)
    clearTimeout(align.current)
    pendingHistory.current = null
    target.current = null
  }

  useLayoutEffect(() => {
    position.current = { offset: 0, content: 0, height: 0 }
    userMovedRef.current = false
    atBottomRef.current = true
    return cancelJump
  }, [view, atBottomRef, userMovedRef])

  function followEnd(animated: boolean, retryBatch = false) {
    cancelJump()
    atBottomRef.current = true
    userMovedRef.current = false
    const p = position.current
    p.offset = Math.max(0, p.content - p.height)
    setAtStart(p.offset <= 1)
    setShowJump(false)
    setNewAt(null)
    // FlatList's last-item estimate omits content padding and can miss a
    // variable-height footer. Use the end of the measured scroll range.
    if (p.height <= 0 || p.content <= 0) return
    const offset = p.offset
    listRef.current?.scrollToOffset({ offset, animated })
    // Android can clamp the first scroll to the previous batch's height.
    // Retry once after layout settles. A new measurement or drag cancels it.
    if (retryBatch && offset > 0) {
      retry.current = setTimeout(() => {
        listRef.current?.scrollToOffset({ offset, animated: false })
      }, 120)
    }
  }

  function measure(retryBatch: boolean) {
    awaitingPage.current = false
    const p = position.current
    const end = Math.max(0, p.content - p.height)
    setOverflow(end > 1)
    if (dragging.current) return
    if (!userMovedRef.current || atBottomRef.current) {
      followEnd(false, retryBatch)
    } else {
      if (p.offset <= 1 && end > 1) readingPosition()
      p.offset = Math.min(p.offset, end)
      setShowJump(end > 1 || hasOlder)
      setAtStart(p.offset <= 1)
    }
  }

  function beginReading() {
    cancelJump()
    userMovedRef.current = true
    atBottomRef.current = false
    setShowJump(true)
  }

  function earlier() {
    beginReading()
    void loadOlder()
  }

  // Native anchoring can move the viewport before the next scroll event
  // reaches JS. Use its actual origin unless taps are still accumulating.
  function readingPosition() {
    const p = position.current
    if (userMovedRef.current && !awaitingPage.current) {
      const y = listRef.current?.getNativeScrollRef?.()?.scrollTop
      if (typeof y === 'number' && Number.isFinite(y)) p.offset = Math.max(0, y)
    }
    return p
  }

  function page(direction: -1 | 1) {
    const p = readingPosition()
    const offset = pageOffset(p, direction)
    if (direction > 0 && offset >= p.content - p.height) {
      followEnd(true)
      return
    }
    if (direction < 0 && p.offset <= 1) {
      if (hasOlder) earlier()
      return
    }
    beginReading()
    // Update synchronously so rapid taps accumulate between native scroll events.
    awaitingPage.current = true
    p.offset = offset
    setAtStart(offset <= 1)
    listRef.current?.scrollToOffset({ offset, animated: false })
    if (direction < 0 && offset > 1 && offset < p.height / 2 && hasOlder && !olderError) void loadOlder()
  }

  function promptTop(key: string) {
    const rect = promptRefs.get(key)?.getBoundingClientRect()
    if (rect?.height && viewport.current) return rect.top - viewport.current.getBoundingClientRect().top
  }

  function alignInput(y: number) {
    beginReading()
    const offset = Math.max(0, readingPosition().offset + y - 8)
    position.current.offset = offset
    setAtStart(offset <= 1)
    listRef.current?.scrollToOffset({ offset, animated: false })
  }

  function previous() {
    const input = previousInput(turns, firstTurn, promptTop)
    if (input) {
      if (input.y !== undefined) alignInput(input.y)
      else jumpToTurn(input.index, input.key)
    } else if (hasOlder && turns.length) {
      beginReading()
      pendingHistory.current = { before, firstKey: turns[0].key, firstPosition: turns[0].events?.[0]?.position }
      void loadOlder()
    }
  }

  // A prepend moves every index. Only search newly loaded rows and only
  // after the cursor changes, so an incoming reply cannot trigger a jump.
  useLayoutEffect(() => {
    const pending = pendingHistory.current
    if (!pending) return
    if (!olderError && pending.before === before) return
    pendingHistory.current = null
    if (olderError) return
    const input = previousPageInput(turns, pending.firstKey, pending.firstPosition)
    if (input) jumpToTurn(input.index, input.key)
  })

  function jumpToTurn(index: number, input?: string) {
    const turn = turns[index]
    if (!turn) return
    beginReading()
    if (index === 0 && !input) {
      position.current.offset = 0
      setAtStart(true)
      listRef.current?.scrollToOffset({ offset: 0, animated: false })
      return
    }
    target.current = { key: turn.key, attempts: 0 }
    listRef.current?.scrollToIndex({ index, animated: false })
    if (input) {
      // Virtualized rows have no geometry until mounted. Locate the actual
      // bubble after the coarse row jump, even for a steer deep inside it.
      const pending = target.current
      let tries = 0
      const settle = () => {
        if (target.current !== pending) return
        const y = promptTop(input)
        if (y !== undefined) alignInput(y)
        else if (++tries < 6) align.current = setTimeout(settle, 90)
      }
      align.current = setTimeout(settle, 90)
    }
  }

  function onScrollToIndexFailed({ index, averageItemLength }: { index: number; averageItemLength: number }) {
    // Use estimates only to mount an unmeasured row. Resolve its key again
    // after each batch, since older history may have arrived in between.
    const pending = target.current
    const list = listRef.current
    if (!pending || !list || list.props.data?.[index]?.key !== pending.key || pending.attempts >= 3) return
    if (pending.attempts++ === 0) list.scrollToOffset({ offset: index * averageItemLength, animated: false })
    clearTimeout(retry.current)
    retry.current = setTimeout(() => {
      if (target.current !== pending || listRef.current !== list) return
      const data = list.props.data
      if (!data) return
      for (let i = 0; i < data.length; i++) {
        if (data[i].key !== pending.key) continue
        list.scrollToIndex({ index: i, animated: false })
        return
      }
    }, 120)
  }

  function onScroll({ nativeEvent }: NativeSyntheticEvent<NativeScrollEvent>) {
    const { contentOffset, layoutMeasurement, contentSize } = nativeEvent
    if (!userMovedRef.current) {
      // A confirmed native scroll needs no second correction during streaming.
      if (Math.abs(contentOffset.y - position.current.offset) <= 1) clearTimeout(retry.current)
      return
    }
    const end = Math.max(0, contentSize.height - layoutMeasurement.height)
    const y = Math.min(end, Math.max(0, contentOffset.y))
    // Android may report the new viewport before onLayout. An unchanged
    // scroll offset shouldn't turn a keyboard resize into history reading.
    const previous = position.current
    const resized = layoutMeasurement.height !== previous.height || contentSize.height !== previous.content
    // A previous tap may still be in the native event queue. A drag or
    // layout change supersedes the command even if its event was coalesced.
    if (awaitingPage.current && !resized && Math.abs(y - previous.offset) > 1) return
    awaitingPage.current = false
    if (resized && atBottomRef.current && y >= previous.offset - 1) return
    position.current = { offset: y, height: layoutMeasurement.height, content: contentSize.height }
    setAtStart(y <= 1)
    // Reflow can temporarily put the end next to the reader. Only a
    // gesture may resume following here. The down button uses followEnd.
    if (dragging.current || atBottomRef.current) atBottomRef.current = end - y <= Math.min(80, end / 2)
    setShowJump(!atBottomRef.current && (end > 1 || hasOlder))
    if (atBottomRef.current) setNewAt(null)
    // Keyboard and layout notifications can repeat the same offset.
    if (dragging.current && hasOlder && y < 160 && y < previous.offset && !olderError && !atBottomRef.current) void loadOlder()
  }

  function endDrag(event: NativeSyntheticEvent<NativeScrollEvent>) {
    onScroll(event)
    dragging.current = false
  }

  return {
    showJump, earlier, viewport, promptRefs,
    onOutgoing() {
      // The footer can grow while the POST is still in flight. Follow that
      // layout immediately, then leave any subsequent drag in control.
      cancelJump()
      atBottomRef.current = true
      userMovedRef.current = false
      setShowJump(false)
      setNewAt(null)
    },
    visible: height >= pagerButtonsHeight && (overflow || hasOlder),
    controls: {
      height, count: turns.length, canGoUp: !atStart || hasOlder, canGoDown: showJump,
      onPage: page, onTurn: jumpToTurn, onPreviousInput: previous, onLatest: () => followEnd(true),
    },
    listProps: {
      // FlatList needs each scroll position to render the next batch of a
      // long conversation, even when several batches fit within 100 ms.
      scrollEventThrottle: 16,
      onScroll,
      onScrollBeginDrag: () => {
        cancelJump()
        dragging.current = true
        userMovedRef.current = true
      },
      onScrollEndDrag: endDrag,
      onMomentumScrollBegin: () => {
        if (userMovedRef.current) dragging.current = true
      },
      onMomentumScrollEnd: endDrag,
      onScrollToIndexFailed,
      onLayout: (event: LayoutChangeEvent) => {
        const next = event.nativeEvent.layout.height
        // Keep exact geometry in the ref. A keyboard resize rarely changes
        // the visible controls, so avoid rendering the whole screen for it.
        setHeight(Math.min(next, maxPagerHeight))
        const previous = position.current.height
        if (next === previous) return
        position.current.height = next
        measure(previous === 0)
      },
      onContentSizeChange: (_width: number, content: number) => {
        if (position.current.content === content) return
        position.current.content = content
        measure(true)
      },
    },
  }
}
