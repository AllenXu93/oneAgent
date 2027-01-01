import { useLayoutEffect, useRef, useState, type RefObject } from 'react'
import type { FlatList, LayoutChangeEvent, NativeScrollEvent, NativeSyntheticEvent } from 'react-native'

import { maxPagerHeight, pagerButtonsHeight, pageOffset } from './conversationPaging'

interface Options<Item> {
  listRef: RefObject<FlatList<Item> | null>
  turns: readonly { key: string }[]
  view: string
  atBottomRef: RefObject<boolean>
  userMovedRef: RefObject<boolean>
  hasOlder: boolean
  olderError: string
  loadOlder: () => Promise<void>
  setNewAt: (value: null) => void
}

export function useConversationPager<Item extends { key: string }>({
  listRef, turns, view, atBottomRef, userMovedRef, hasOlder, olderError, loadOlder, setNewAt,
}: Options<Item>) {
  const position = useRef({ offset: 0, content: 0, height: 0 })
  const [height, setHeight] = useState(0)
  const [overflow, setOverflow] = useState(false)
  const [atStart, setAtStart] = useState(true)
  const [showJump, setShowJump] = useState(false)
  const dragging = useRef(false)
  const retry = useRef<ReturnType<typeof setTimeout> | undefined>(undefined)
  const target = useRef<{ key: string; attempts: number } | null>(null)

  function cancelJump() {
    dragging.current = false
    clearTimeout(retry.current)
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
    const p = position.current
    const end = Math.max(0, p.content - p.height)
    setOverflow(end > 1)
    if (dragging.current) return
    if (!userMovedRef.current || atBottomRef.current || (end <= 1 && !hasOlder)) {
      followEnd(false, retryBatch)
    } else {
      p.offset = Math.min(p.offset, end)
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

  function page(direction: -1 | 1) {
    const p = position.current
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
    p.offset = offset
    setAtStart(offset <= 1)
    listRef.current?.scrollToOffset({ offset, animated: false })
  }

  function jumpToTurn(index: number) {
    const turn = turns[index]
    if (!turn) return
    beginReading()
    if (index === 0) {
      position.current.offset = 0
      setAtStart(true)
      listRef.current?.scrollToOffset({ offset: 0, animated: false })
      return
    }
    target.current = { key: turn.key, attempts: 0 }
    listRef.current?.scrollToIndex({ index, animated: false })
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
    if (resized && atBottomRef.current && y >= previous.offset - 1) return
    position.current = { offset: y, height: layoutMeasurement.height, content: contentSize.height }
    setAtStart(y <= 1)
    atBottomRef.current = end - y <= Math.min(80, end / 2)
    setShowJump(!atBottomRef.current)
    if (atBottomRef.current) setNewAt(null)
    // Keyboard and layout notifications can repeat the same offset.
    if (dragging.current && hasOlder && y < 160 && y < previous.offset && !olderError && !atBottomRef.current) void loadOlder()
  }

  function endDrag(event: NativeSyntheticEvent<NativeScrollEvent>) {
    onScroll(event)
    dragging.current = false
  }

  return {
    showJump, earlier,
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
      onPage: page, onTurn: jumpToTurn, onLatest: () => followEnd(true),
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
