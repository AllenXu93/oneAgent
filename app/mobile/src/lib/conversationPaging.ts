// The pager stops growing once the buttons and all 16 ticks fit.
export const pagerButtonsHeight = 104
export const pagerTickLimit = 16
export const pagerTickHeight = 9
export const maxPagerHeight = pagerButtonsHeight + pagerTickLimit * pagerTickHeight

export interface ReadingPosition {
  offset: number
  height: number
  content: number
}

export function pageOffset({ offset, height, content }: ReadingPosition, direction: -1 | 1) {
  const end = Math.max(0, content - height)
  const start = Math.min(end, Math.max(0, offset))
  // Leave a few lines visible so the reader can pick up the sentence.
  const distance = height - Math.min(64, height * 0.15)
  return Math.min(end, Math.max(0, start + direction * distance))
}

// Even a densely packed rail must reach both ends of the loaded history.
export function turnAtPosition(y: number, height: number, count: number) {
  // Give the outermost marks a forgiving touch area, even with hundreds of turns.
  const inset = Math.min(12, height / 4)
  const fraction = (y - inset) / (height - 2 * inset)
  return Math.max(0, Math.min(count - 1, Math.round(fraction * (count - 1))))
}

export type PagerTurn = {
  key: string
  events?: readonly { position?: number }[]
  blocks: readonly { kind: string; position?: number }[]
}

// A turn can have several user messages, including image-only steers.
export function inputKey(turn: string, ordinal: number) {
  return ordinal + ':' + turn
}

export function previousInput(turns: readonly PagerTurn[], first: number, top: (key: string) => number | undefined) {
  for (let i = Math.min(first, turns.length - 1); i >= 0; i--) {
    const turn = turns[i]
    let count = 0
    for (const block of turn.blocks) if (block.kind === 'user') count++
    while (count > 0) {
      const key = inputKey(turn.key, --count)
      const y = top(key)
      // The first visible turn can start several screens above the reader.
      // Skip already visible prompts, including one we just aligned.
      if (y !== undefined ? y < -1 : i < first) return { index: i, key, y }
    }
  }
}

// An event page may start in the middle of a turn. Its earlier prompts
// belong to this prepend too, but a new steer arriving at the tail does not.
export function previousPageInput(turns: readonly PagerTurn[], firstKey: string, firstPosition?: number) {
  const boundary = turns.findIndex(turn => turn.key === firstKey)
  if (boundary < 0) return
  const earlier = turns.slice(0, boundary)
  if (firstPosition) {
    const blocks = turns[boundary].blocks.filter(block => block.position && block.position < firstPosition)
    earlier.push({ key: firstKey, blocks })
  }
  return previousInput(earlier, earlier.length, () => undefined)
}
