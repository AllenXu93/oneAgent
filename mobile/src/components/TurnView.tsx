import { memo, useEffect, useMemo, useState, type ReactNode } from 'react'
import { ActivityIndicator, Pressable, ScrollView, StyleSheet, Text, View } from 'react-native'
import {
  ChevronRight,
  ChevronUp,
  Circle,
  Clock,
  FileText,
  Globe,
  Info,
  Lightbulb,
  ListChecks,
  MessageSquare,
  Pencil,
  Search,
  Terminal,
  TriangleAlert,
} from 'lucide-react-native'

import type { TranscriptEvent } from '@/lib/api'
import { clock } from '@/lib/format'
import type { DraftImage } from '@/lib/imageDrafts'
import type { TurnResult } from '@/lib/results'
import { mono, radius, useTheme, type Palette } from '@/lib/theme'
import {
  elapsedLabel,
  oneLine,
  sameEvents,
  traceAt,
  turnParts,
  type Turn,
  type TurnBlock,
  type TurnTool,
} from '@/lib/turns'
import { DraftImages } from './DraftImages'
import { MessageParts } from './ResultMedia'
import { TurnResultsEntry } from './TurnResults'
import { CopyText } from './CopyText'

const outputLimit = 20_000

function clipped(text?: string): string {
  if (!text) return ''
  if (text.length <= outputLimit) return text
  return text.slice(0, outputLimit) + `\n… 已截断 ${text.length - outputLimit} 字符`
}

function pretty(value: unknown): string {
  if (value == null) return ''
  if (typeof value === 'string') return clipped(value)
  try {
    return clipped(JSON.stringify(value, null, 2) ?? '')
  } catch {
    return clipped(String(value))
  }
}

// stepFace is a log row's mark, its word and the line it shows, matching the
// desktop's activity log. A failed step says so; a pending one is still running.
function stepFace(block: TurnBlock, c: Palette): { mark: ReactNode; label: string; text: string; color: string } {
  if (block.kind === 'tool') {
    const tool = block.tool
    if (!tool) return { mark: <Circle size={11} color={c.muted} strokeWidth={2} />, label: '工具', text: '', color: c.muted }
    const face = toolFace(tool, c)
    if (tool.status === 'pending') return { ...face, label: '运行中…', color: c.warning }
    if (tool.status === 'failed') return { ...face, label: '失败', color: c.danger }
    return face
  }
  if (block.kind === 'thinking') {
    return {
      mark: <Lightbulb size={12} color={c.muted} strokeWidth={1.7} />,
      label: '思考',
      text: oneLine(block.text, 80),
      color: c.muted,
    }
  }
  if (block.kind === 'assistant') {
    return {
      mark: <MessageSquare size={12} color={c.muted} strokeWidth={1.7} />,
      label: '回复',
      text: oneLine(block.text, 80),
      color: c.muted,
    }
  }
  return {
    mark: <Info size={12} color={c.muted} strokeWidth={1.7} />,
    label: '提示',
    text: oneLine(block.text, 80),
    color: c.muted,
  }
}

function toolFace(tool: TurnTool, c: Palette): { mark: ReactNode; label: string; text: string; color: string } {
  const text = toolText(tool)
  const icon = { size: 12, color: c.muted, strokeWidth: 1.7 as const }
  switch (tool.kind) {
    case 'shell':
      return { mark: <Terminal {...icon} />, label: '已运行', text, color: c.muted }
    case 'read':
      return { mark: <FileText {...icon} />, label: '已读取', text, color: c.muted }
    case 'write':
      return { mark: <Pencil {...icon} />, label: '已写入', text, color: c.muted }
    case 'edit':
      return { mark: <Pencil {...icon} />, label: '已编辑', text, color: c.muted }
    case 'search':
      return { mark: <Search {...icon} />, label: '已搜索', text, color: c.muted }
    case 'web':
      return { mark: <Globe {...icon} />, label: '已搜索网页', text, color: c.muted }
    case 'task':
      return { mark: <ListChecks {...icon} />, label: '已运行任务', text, color: c.muted }
    default:
      return { mark: <Circle size={11} color={c.muted} strokeWidth={2} />, label: '已调用', text, color: c.muted }
  }
}

// toolText is the one line a log row shows for a call.
function toolText(tool: TurnTool): string {
  for (const value of [tool.summary, tool.command, tool.path, tool.pattern, tool.name]) {
    if (value && value.trim()) return oneLine(value, 160)
  }
  return ''
}

// stepsLabel names what the fold holds the way the desktop does: "运行了命令、
// 读取了文件" rather than a count of opaque items.
function stepsLabel(hidden: TurnBlock[]): string {
  const seen = new Set<string>()
  const parts: string[] = []
  let tools = 0
  for (const block of hidden) {
    if (block.kind !== 'tool' || !block.tool) continue
    tools++
    const kind = block.tool.kind ?? 'other'
    if (seen.has(kind)) continue
    seen.add(kind)
    parts.push(kindLabel(kind))
  }
  if (tools === 0) return `中间步骤 · ${hidden.length} 项`
  return parts.join('、')
}

function kindLabel(kind: string): string {
  switch (kind) {
    case 'shell':
      return '运行了命令'
    case 'read':
      return '读取了文件'
    case 'write':
      return '写入了文件'
    case 'edit':
      return '修改了文件'
    case 'search':
      return '搜索了文件'
    case 'web':
      return '已搜索网页'
    case 'task':
      return '运行了任务'
    default:
      return '调用了工具'
  }
}

// diffLines is the compact unified diff a change shows: the common head and
// tail are dropped, and what is left is marked removed or added.
function diffLines(oldText: string, newText: string): { sign: string; text: string }[] {
  const oldLines = oldText ? oldText.split('\n') : []
  const newLines = newText ? newText.split('\n') : []
  let head = 0
  while (head < oldLines.length && head < newLines.length && oldLines[head] === newLines[head]) head++
  let tail = 0
  while (
    tail < oldLines.length - head &&
    tail < newLines.length - head &&
    oldLines[oldLines.length - 1 - tail] === newLines[newLines.length - 1 - tail]
  ) {
    tail++
  }
  const out: { sign: string; text: string }[] = []
  for (const line of oldLines.slice(head, oldLines.length - tail)) out.push({ sign: '-', text: line })
  for (const line of newLines.slice(head, newLines.length - tail)) out.push({ sign: '+', text: line })
  return out
}

function CodeBlock({ label, text, color }: { label?: string; text: string; color?: string }) {
  const { c } = useTheme()
  if (!text) return null
  return (
    <View style={{ gap: 4 }}>
      {label ? <Text style={[styles.blockLabel, { color: c.muted }]}>{label}</Text> : null}
      <Text selectable style={[styles.monoText, { color: color ?? c.text, backgroundColor: c.canvas }]}>
        {text}
      </Text>
    </View>
  )
}

function ToolDetails({ tool }: { tool: TurnTool }) {
  const { c } = useTheme()
  const diff = useMemo(
    () => (tool.oldText || tool.newText ? diffLines(tool.oldText ?? '', tool.newText ?? '') : []),
    [tool.oldText, tool.newText],
  )
  const showInput = !tool.command && !diff.length && tool.input != null
  return (
    <View style={styles.details}>
      {tool.command ? <CodeBlock text={`$ ${tool.command}`} /> : null}
      {tool.path ? <Text style={[styles.detailLine, { color: c.muted }]}>{tool.path}</Text> : null}
      {tool.pattern ? <Text style={[styles.detailLine, { color: c.muted }]}>pattern {tool.pattern}</Text> : null}
      {diff.length ? (
        <View style={{ gap: 4 }}>
          <Text style={[styles.blockLabel, { color: c.muted }]}>变更</Text>
          <View style={[styles.diff, { backgroundColor: c.canvas }]}>
            {diff.map((line, index) => (
              <Text
                key={index}
                style={[
                  styles.diffLine,
                  { color: line.sign === '-' ? c.danger : c.success },
                ]}
              >
                {line.sign} {line.text}
              </Text>
            ))}
          </View>
        </View>
      ) : null}
      {showInput ? <CodeBlock label="参数" text={pretty(tool.input)} /> : null}
      {tool.output ? <CodeBlock label="输出" text={clipped(tool.output)} /> : null}
      {tool.output && tool.outputBytes && tool.outputBytes > tool.output.length ? (
        <Text style={[styles.detailLine, { color: c.muted }]}>
          共 {tool.outputBytes} 字节，已截断
        </Text>
      ) : null}
      {!tool.output && tool.status === 'pending' ? (
        <Text style={[styles.detailLine, { color: c.muted }]}>等待输出…</Text>
      ) : null}
    </View>
  )
}

// StepRow is one line of the activity log: what ran, and the command or path it
// ran on. Tapping the line shows its details under it.
function StepRow({ block, turnID }: { block: TurnBlock; turnID?: string }) {
  const { c } = useTheme()
  const [open, setOpen] = useState(false)
  const face = stepFace(block, c)
  const expandable =
    (block.kind === 'tool' &&
      (!!block.tool?.command ||
        !!block.tool?.path ||
        !!block.tool?.pattern ||
        !!block.tool?.output ||
        !!block.parts?.length ||
        block.tool?.input != null ||
        !!block.tool?.oldText ||
        !!block.tool?.newText)) ||
    (block.kind !== 'tool' && (!!block.text || !!block.parts?.length))
  return (
    <View>
      <Pressable
        onPress={() => expandable && setOpen((value) => !value)}
        style={styles.stepRow}
        accessibilityRole={expandable ? 'button' : undefined}
        accessibilityState={expandable ? { expanded: open } : undefined}
      >
        {face.mark}
        <Text style={[styles.stepLabel, { color: face.color }]} numberOfLines={1}>
          {face.label}
        </Text>
        {face.text ? (
          <Text style={[styles.stepText, { color: c.muted }]} numberOfLines={1}>
            {face.text}
          </Text>
        ) : (
          <View style={{ flex: 1 }} />
        )}
        {expandable ? (
          <ChevronRight
            size={11}
            color={c.muted}
            strokeWidth={1.8}
            style={{ transform: [{ rotate: open ? '90deg' : '0deg' }] }}
          />
        ) : null}
      </Pressable>
      {open ? (
        <View style={styles.stepDetails}>
          {block.kind === 'tool' && block.tool ? (
            <>
              <ToolDetails tool={block.parts?.length ? { ...block.tool, output: undefined, outputBytes: undefined } : block.tool} />
              {!!block.parts?.length && <MessageParts parts={block.parts} text={block.tool.output ?? ''} turnID={turnID}
                renderText={value => <CodeBlock label="输出" text={clipped(value)} />} />}
            </>
          ) : block.kind === 'assistant' ? (
            <MessageParts parts={block.parts} text={block.text ?? ''} turnID={turnID} />
          ) : (
            <Text selectable style={[styles.stepBody, { color: c.muted }]}>
              {clipped(block.text)}
            </Text>
          )}
        </View>
      ) : null}
    </View>
  )
}

// Trace is the turn's one fold. Its header is the status line, and opening it
// shows the work under the header, before the answer; the bottom-left button
// and the header change the same state, so a turn cannot be half open.
function Trace({ turn, hidden }: { turn: Turn; hidden: TurnBlock[] }) {
  const { c } = useTheme()
  const [open, setOpen] = useState(false)
  // A running turn's elapsed time ticks on its own; the transcript pushes may
  // be quiet for a long tool call.
  const [, setTick] = useState(0)
  useEffect(() => {
    if (!turn.running) return
    const timer = setInterval(() => setTick((value) => value + 1), 1000)
    return () => clearInterval(timer)
  }, [turn.running])

  const elapsed = elapsedLabel(turn.started, turn.finished, turn.running)
  const foldable = hidden.length > 0
  const running = turn.running
  const latest = turn.blocks[turn.blocks.length - 1]
  const waiting = running && latest?.waitingForWriter ? latest.text : undefined
  const runningTool = useMemo(() => {
    for (let i = turn.blocks.length - 1; i >= 0; i--) {
      const block = turn.blocks[i]
      if (block.kind === 'tool' && block.tool?.status === 'pending') return block.tool
    }
    return undefined
  }, [turn.blocks])

  if (!running && !foldable && !elapsed) return null

  const runningText = runningTool ? toolText(runningTool) : ''
  return (
    <View style={styles.trace}>
      <Pressable
        onPress={() => foldable && setOpen((value) => !value)}
        style={styles.traceHead}
        accessibilityRole={foldable ? 'button' : undefined}
        accessibilityState={foldable ? { expanded: open } : undefined}
      >
        {running && !waiting ? (
          <ActivityIndicator size="small" color={c.warning} style={styles.spinner} />
        ) : null}
        <Text style={[styles.traceText, { color: c.muted }]}>
          {waiting ?? (running ? (elapsed ? `正在执行… · 用时 ${elapsed}` : '正在执行…') : elapsed ? `用时 ${elapsed}` : '运行步骤')}
        </Text>
        {running && runningText ? (
          <Text style={[styles.traceText, { color: c.muted, flexShrink: 1 }]} numberOfLines={1}>
            · {oneLine(runningText, 50)}
          </Text>
        ) : (
          <View style={{ flex: 1 }} />
        )}
        {foldable ? (
          <ChevronRight
            size={11}
            color={c.muted}
            strokeWidth={1.8}
            style={{ transform: [{ rotate: open ? '90deg' : '0deg' }] }}
          />
        ) : null}
      </Pressable>
      {open && foldable ? (
        <View style={styles.traceBody}>
          <Text style={[styles.stepsLabel, { color: c.muted }]} numberOfLines={1}>
            {stepsLabel(hidden)}
          </Text>
          <ScrollView style={styles.steps} nestedScrollEnabled>
            <View style={{ gap: 1 }}>
              {hidden.map((block, index) => (
                <StepRow key={block.tool?.callId || `${block.kind}-${index}`} block={block} turnID={turn.id} />
              ))}
            </View>
          </ScrollView>
          <View style={[styles.divider, { backgroundColor: c.border }]} />
          <Pressable
            onPress={() => setOpen(false)}
            style={styles.collapse}
            accessibilityRole="button"
            accessibilityLabel="收起运行步骤"
          >
            <ChevronUp size={11} color={c.muted} strokeWidth={1.8} />
            <Text style={[styles.traceText, { color: c.muted }]}>收起</Text>
          </Pressable>
        </View>
      ) : null}
    </View>
  )
}

function UserBlock({ block, turnID }: { block: TurnBlock; turnID?: string }) {
  const { c } = useTheme()
  return (
    <View style={styles.userWrap}>
      <View style={[styles.userBubble, { backgroundColor: c.bubble }]}>
        <MessageParts parts={block.parts} text={block.text ?? ''} turnID={turnID}
          renderText={value => value ? <Text selectable style={[styles.body, { color: c.text }]}>{value}</Text> : null} />
      </View>
      <View style={styles.stampRow}>
        <Text style={[styles.stamp, { color: c.muted }]}>{clock(block.time)}</Text>
      </View>
    </View>
  )
}

function ErrorBlock({ block }: { block: TurnBlock }) {
  const { c } = useTheme()
  return (
    <View style={[styles.error, { borderColor: c.danger }]}>
      <TriangleAlert size={14} color={c.danger} strokeWidth={1.8} />
      <View style={{ flex: 1, gap: 2 }}>
        <Text style={[styles.errorLabel, { color: c.danger }]}>错误</Text>
        <Text selectable style={[styles.errorBody, { color: c.danger }]}>
          {block.text}
        </Text>
      </View>
    </View>
  )
}

// TurnRow draws one turn: the messages that are the conversation, and the
// single fold that holds the work between them.
function TurnRowBase({ turn, result }: { turn: Turn; result?: TurnResult }) {
  const { c } = useTheme()
  const parts = useMemo(() => turnParts(turn), [turn])
  const at = traceAt(turn, parts.hidden, parts.final)
  const trace = <Trace key="trace" turn={turn} hidden={parts.hidden} />
  const rows: ReactNode[] = []
  turn.blocks.forEach((block, index) => {
    if (index === at) rows.push(trace)
    if (!parts.visible.has(block)) return
    switch (block.kind) {
      case 'user':
        rows.push(<UserBlock key={`user-${index}`} block={block} turnID={turn.id} />)
        break
      case 'assistant':
        rows.push(
          <View key={`assistant-${index}`} style={styles.assistant}>
            <MessageParts parts={block.parts} text={block.text ?? ''} turnID={turn.id} />
            <CopyText text={block.parts?.length
              ? block.parts.flatMap(part => part.type === 'text' && part.text ? [part.text] : []).join('\n\n')
              : block.text ?? ''} label="复制回复" />
            {block === parts.final && turn.id
              ? <TurnResultsEntry turnID={turn.id} result={result} stamp={clock(block.time)} canShare={!turn.running} />
              : <Text style={[styles.stamp, { color: c.muted }]}>{clock(block.time)}</Text>}
          </View>,
        )
        break
      case 'error':
        rows.push(<ErrorBlock key={`error-${index}`} block={block} />)
        break
    }
  })
  if (at >= turn.blocks.length) rows.push(trace)
  if (turn.id && !parts.final) {
    rows.push(<TurnResultsEntry key="results" turnID={turn.id} result={result} />)
  }
  if (!rows.length) return null
  return <View style={styles.turn}>{rows}</View>
}

// A push keeps the earlier turns' events by reference, so comparing them
// skips a row whose content did not change — including the markdown behind it.
export const TurnRow = memo(
  TurnRowBase,
  (prev, next) =>
    prev.turn.running === next.turn.running && prev.result === next.result && sameEvents(prev.turn.events, next.turn.events),
)

// EchoRow is a message typed on the phone that the transcript has not caught
// up with yet, drawn where the real message will land.
export function EchoRow({ text, at, images, state }: { text: string; at: string; images: DraftImage[]; state: string }) {
  const { c } = useTheme()
  return (
    <View style={styles.userWrap}>
      <View style={[styles.userBubble, { backgroundColor: c.bubble }]}>
        {text ? <Text selectable style={[styles.body, { color: c.text }]}>{text}</Text> : null}
        <DraftImages images={images} />
      </View>
      <View style={styles.stampRow}>
        <Clock size={10} color={c.muted} strokeWidth={1.8} />
        <Text style={[styles.stamp, { color: c.muted }]}>{state} · {clock(at)}</Text>
      </View>
    </View>
  )
}

export function UsageFooter({ events }: { events: TranscriptEvent[] }) {
  const { c } = useTheme()
  let calls = 0
  let input = 0
  let output = 0
  let cacheRead = 0
  for (const event of events) {
    if (!event.usage) continue
    calls += 1
    input += event.usage.input ?? 0
    output += event.usage.output ?? 0
    cacheRead += event.usage.cache_read ?? 0
  }
  if (!calls) return null
  const parts = [`↑ ${input.toLocaleString()}`, `↓ ${output.toLocaleString()}`]
  if (cacheRead) parts.push(`cache ${cacheRead.toLocaleString()}`)
  return <Text style={[styles.usage, { color: c.muted }]}>{parts.join(' · ')}</Text>
}

const styles = StyleSheet.create({
  turn: {
    marginBottom: 16,
  },
  userWrap: {
    alignItems: 'flex-end',
    marginBottom: 10,
  },
  userBubble: {
    maxWidth: '82%',
    borderRadius: 12,
    borderBottomRightRadius: 4,
    paddingHorizontal: 13,
    paddingVertical: 9,
  },
  assistant: {
    marginBottom: 10,
  },
  body: {
    fontSize: 15,
    lineHeight: 22,
  },
  stamp: {
    fontSize: 11.5,
  },
  stampRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    marginTop: 4,
  },
  trace: {
    marginBottom: 10,
  },
  traceHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 5,
    alignSelf: 'flex-start',
    paddingVertical: 3,
  },
  spinner: {
    transform: [{ scale: 0.6 }],
    marginHorizontal: -4,
  },
  traceText: {
    fontSize: 11.5,
  },
  traceBody: {
    marginTop: 2,
    paddingLeft: 4,
    paddingRight: 2,
    paddingBottom: 2,
  },
  stepsLabel: {
    fontSize: 11.5,
    paddingHorizontal: 2,
    paddingVertical: 3,
  },
  steps: {
    maxHeight: 240,
  },
  stepRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 7,
    paddingVertical: 5,
    paddingHorizontal: 2,
  },
  stepLabel: {
    fontSize: 11,
  },
  stepText: {
    flex: 1,
    fontSize: 11.5,
  },
  stepDetails: {
    paddingLeft: 26,
    paddingBottom: 6,
    paddingRight: 2,
    gap: 6,
  },
  stepBody: {
    fontSize: 11.5,
    lineHeight: 17,
  },
  details: {
    gap: 8,
  },
  blockLabel: {
    fontSize: 11.5,
    fontWeight: '600',
  },
  detailLine: {
    fontSize: 11,
  },
  monoText: {
    fontFamily: mono,
    fontSize: 11.5,
    lineHeight: 17,
    borderRadius: 6,
    padding: 8,
  },
  diff: {
    borderRadius: 6,
    paddingVertical: 6,
    paddingHorizontal: 8,
    gap: 1,
  },
  diffLine: {
    fontFamily: mono,
    fontSize: 11,
    lineHeight: 16,
  },
  divider: {
    height: StyleSheet.hairlineWidth,
    marginTop: 4,
  },
  collapse: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    paddingVertical: 6,
    paddingHorizontal: 2,
    alignSelf: 'flex-start',
  },
  error: {
    flexDirection: 'row',
    alignItems: 'flex-start',
    gap: 8,
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
    padding: 10,
    marginBottom: 8,
  },
  errorLabel: {
    fontSize: 10,
    fontWeight: '600',
  },
  errorBody: {
    fontSize: 12,
    lineHeight: 18,
  },
  usage: {
    fontSize: 11,
    textAlign: 'center',
    marginVertical: 8,
  },
})
