import { memo, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react'
import { ActivityIndicator, Pressable, ScrollView, StyleSheet, Text, View, type ViewInstance } from 'react-native'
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
  Monitor,
  Pencil,
  Search,
  Terminal,
  TriangleAlert,
} from 'lucide-react-native'

import { inputKey } from '@/lib/conversationPaging'
import type { TranscriptEvent } from '@/lib/api'
import { useSingleFlight } from '@/lib/polling'
import { stepLabel } from '../../../../shared/conversation-summary.ts'
import { detailBlocks, type StoredTurn } from '@/lib/turnDetail'
import { clock, statusLabel } from '@/lib/format'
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
import { SessionLinkContext, useFileLinks, WatchTargets } from '@/lib/fileLinkContext'
import { fileTargetAtLine } from '@/lib/fileLinks'
import { legacyReply, messageText } from '@/lib/promptDisplay'
import { MessageActions } from './CopyText'
import { DraftImages } from './DraftImages'
import { MarkdownView } from './MarkdownView'
import { MessageParts, ResultMediaContext } from './ResultMedia'
import { TurnResultsEntry } from './TurnResults'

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
function stepFace(block: TurnBlock, c: Palette, interaction?: string): { mark: ReactNode; label: string; text: string; color: string } {
  if (block.computerComplete) return { mark: <Monitor size={12} color={c.muted} />, label: '已完成', text: block.text ?? '', color: c.muted }
  if (block.kind === 'tool') {
    const tool = block.tool
    if (!tool) return { mark: <Circle size={11} color={c.muted} strokeWidth={2} />, label: '工具', text: '', color: c.muted }
    const face = toolFace(tool, c)
    if (tool.status === 'pending') return { ...face, label: interaction ?? '运行中…', color: interaction ? c.warning : c.running }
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
    case 'computer':
      return { mark: <Monitor {...icon} />, label: '电脑操作', text, color: c.muted }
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
      <Text selectable style={[styles.monoText, { color: color ?? c.text, backgroundColor: c.bubble }]}>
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
      {tool.path ? <Text selectable style={[styles.detailLine, { color: c.text }]}>{tool.path}</Text> : null}
      {tool.pattern ? <Text selectable style={[styles.detailLine, { color: c.text }]}>pattern {tool.pattern}</Text> : null}
      {diff.length ? (
        <View style={{ gap: 4 }}>
          <Text style={[styles.blockLabel, { color: c.muted }]}>变更</Text>
          <View style={[styles.diff, { backgroundColor: c.bubble }]}>
            {diff.map((line, index) => (
              <Text
                key={index}
                selectable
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
function StepRow({ block, turnID, interaction }: { block: TurnBlock; turnID?: string; interaction?: string }) {
  const { c } = useTheme()
  const [open, setOpen] = useState(false)
  const face = stepFace(block, c, interaction)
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
        onPress={expandable ? () => setOpen((value) => !value) : undefined}
        style={({ pressed }) => [styles.stepRow, pressed && { backgroundColor: c.pressed }]}
        accessible={expandable}
        accessibilityRole={expandable ? 'button' : undefined}
        accessibilityState={expandable ? { expanded: open } : undefined}
      >
        {face.mark}
        <View style={styles.stepSummary}>
          <Text style={[styles.stepLabel, { color: face.color }]}>
            {face.label}
          </Text>
          {face.text ? (
            <Text style={[styles.stepText, { color: c.text }]} numberOfLines={1}>
              {face.text}
            </Text>
          ) : null}
        </View>
        {expandable ? (
          <ChevronRight
            size={14}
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
function Trace({ turn, hidden, loadDetail, running, interaction }: {
  interaction?: string
  running: boolean
  turn: Turn; hidden: TurnBlock[]; loadDetail?: (key: string, signal: AbortSignal) => Promise<StoredTurn>
}) {
  const { c } = useTheme()
  const [open, setOpen] = useState(false)
  // A running turn's elapsed time ticks on its own; the transcript pushes may
  // be quiet for a long tool call.
  const [, setTick] = useState(0)
  useEffect(() => {
    if (!running) return
    const timer = setInterval(() => setTick((value) => value + 1), 1000)
    return () => clearInterval(timer)
  }, [running])

  const elapsed = elapsedLabel(turn.started, turn.finished, running)
  const foldable = hidden.length > 0
  const group = hidden[0]?.steps
  const identity = group ?? turn.events
  const [detail, setDetail] = useState<{ identity: typeof identity; steps: TurnBlock[] }>()
  const [state, setState] = useState('')
  const steps = detail?.identity === identity ? detail.steps : undefined
  const legacy = !turn.running && hidden.some(block => block.tool?.callId)
  const canExpand = !!loadDetail && !steps && (!!group || legacy)
  const expand = useSingleFlight(identity, canExpand, async signal => {
    if (!loadDetail) return
    setState('加载中…')
    try {
      const full = await loadDetail(turn.key, signal)
      if (signal.aborted) return
      let blocks: TurnBlock[]
      if (group) {
        blocks = detailBlocks({ ...full, blocks: full.blocks.slice(group.from, group.to) })
        if (blocks.length !== group.to - group.from || blocks.some(b => b.kind !== 'tool' && b.kind !== 'thinking' && !b.computerComplete)) {
          throw new Error('步骤已变化')
        }
      } else {
        // Old gateways serve individual calls. Enrich only this group's calls.
        const calls = new Map(detailBlocks(full).filter(b => b.tool?.callId).map(b => [b.tool!.callId, b]))
        blocks = hidden.map(b => (b.tool && calls.get(b.tool.callId)) || b)
      }
      setDetail({ identity, steps: blocks })
      setState('')
    } catch {
      if (!signal.aborted) setState('加载失败，点击重试')
    }
  })
  const shown = steps ?? (group ? [] : hidden)
  const latest = turn.blocks[turn.blocks.length - 1]
  const waiting = interaction ?? (running && latest?.waitingForWriter ? latest.text : undefined)
  const runningTool = useMemo(() => {
    for (let i = turn.blocks.length - 1; i >= 0; i--) {
      const block = turn.blocks[i]
      if (block.kind === 'tool' && block.tool?.status === 'pending') return block.tool
    }
    return undefined
  }, [turn.blocks])

  if (!running && !foldable && !elapsed) return null

  const runningText = runningTool ? toolText(runningTool) : ''
  const duration = elapsed ? `用时 ${elapsed}` : ''
  const status = group ? stepLabel(group, interaction) : waiting ?? (running ? ['正在执行…', duration].filter(Boolean).join(' · ') : duration || '运行步骤')
  return (
    <View style={styles.trace}>
      <Pressable
        onPress={foldable ? () => {
          const retry = open && !!group && !steps
          if ((!open || retry) && canExpand) void expand()
          setOpen(retry || !open)
        } : undefined}
        style={({ pressed }) => [styles.traceHead, pressed && { backgroundColor: c.pressed }]}
        accessible={foldable}
        accessibilityRole={foldable ? 'button' : undefined}
        accessibilityState={foldable ? { expanded: open } : undefined}
      >
        {running && !waiting
          ? <ActivityIndicator size="small" color={c.running} />
          : <Clock size={16} color={waiting ? c.warning : c.muted} strokeWidth={1.8} />}
        <View style={styles.stepSummary}>
          <Text style={[styles.traceText, { color: waiting ? c.warning : running ? c.running : c.muted }]}>
            {status}
          </Text>
          {running && !waiting && runningText ? (
            <Text style={[styles.traceText, { color: c.muted }]} numberOfLines={1}>
              {oneLine(runningText, 50)}
            </Text>
          ) : null}
        </View>
        {foldable ? (
          <ChevronRight
            size={14}
            color={c.muted}
            strokeWidth={1.8}
            style={{ transform: [{ rotate: open ? '90deg' : '0deg' }] }}
          />
        ) : null}
      </Pressable>
      {open && foldable ? (
        <View style={[styles.traceBody, { borderColor: c.border }]}>
          <Text style={[styles.stepsLabel, { color: c.muted }]}>
            {shown.length ? stepsLabel(shown) : state || '暂无步骤详情'}
          </Text>
          <ScrollView style={styles.steps} nestedScrollEnabled>
            <View style={{ gap: 1 }}>
              {shown.map((block, index) => (
                <StepRow key={block.tool?.callId || `${block.kind}-${index}`} block={block} turnID={turn.id} interaction={interaction} />
              ))}
            </View>
          </ScrollView>
          <Pressable
            onPress={() => setOpen(false)}
            style={({ pressed }) => [styles.collapse, pressed && { backgroundColor: c.pressed }]}
            accessibilityRole="button"
            accessibilityLabel="收起运行步骤"
          >
            <ChevronUp size={14} color={c.muted} strokeWidth={1.8} />
            <Text style={[styles.traceText, { color: c.muted }]}>收起</Text>
          </Pressable>
        </View>
      ) : null}
    </View>
  )
}

type PromptRefs = Map<string, ViewInstance>

function UserBlock({ block, turnID, anchor, promptRefs }: {
  block: TurnBlock
  turnID?: string
  anchor: string
  promptRefs?: PromptRefs
}) {
  const { c } = useTheme()
  const links = useFileLinks()
  const media = useContext(ResultMediaContext)
  const legacy = !block.display && media?.connection.session.engine === 'codex'
  const body = block.display ?? block
  const text = legacy ? legacyReply(body.text ?? '') : body.text ?? ''
  const parts = legacy ? body.parts?.map(p => p.type === 'text' && p.text ? { ...p, text: legacyReply(p.text) } : p) : body.parts
  const register = useCallback((node: ViewInstance | null) => {
    if (node) promptRefs?.set(anchor, node)
    else promptRefs?.delete(anchor)
  }, [anchor, promptRefs])
  return (
    <View style={styles.userWrap} collapsable={false} ref={register}>
      <View style={[styles.userBubble, { backgroundColor: c.bubble }]}>
        {block.display?.files?.map(path => {
          const target = links && fileTargetAtLine(path, links.cwd)
          return <Text selectable key={path} style={{ color: target ? c.accent : c.text }}
            onPress={target ? () => links?.open(target) : undefined}>{path}</Text>
        })}
        <MessageParts parts={parts} text={text} turnID={turnID} />
      </View>
      <View style={styles.stampRow}>
        <MessageActions text={messageText(text, parts)} label="复制消息" />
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
        <Text style={[styles.errorLabel, { color: c.danger }]}>{block.writerConflict ? '消息未发送' : '错误'}</Text>
        <Text selectable style={[styles.errorBody, { color: c.danger }]}>
          {block.text}
        </Text>
      </View>
    </View>
  )
}

// TurnRow draws one turn: the messages that are the conversation, and the
// single fold that holds the work between them.
function WatchCard({ block }: { block: TurnBlock }) {
  const { c } = useTheme()
  const openSession = useContext(SessionLinkContext)
  const targets = useContext(WatchTargets)
  const watch = block.watch
  if (!watch) return <Text selectable style={{ color: c.muted }}>{block.text}</Text>
  const target = targets.get(watch.session)
  const label = statusLabel(watch)
  return (
    <View style={[styles.watch, { borderColor: c.border }]}>
      <Pressable accessibilityRole="button" accessibilityHint="打开被监听的会话"
        disabled={!openSession} onPress={() => openSession?.(watch.session, true)}
        style={({ pressed }) => [styles.watchRow, { opacity: pressed ? 0.6 : 1 }]}>
        <MessageSquare size={17} color={c.accent} />
        <View style={{ flex: 1, gap: 4 }}>
          <Text style={{ color: watch.error ? c.danger : c.text, fontWeight: '600' }}>会话监听 · {label}</Text>
          <Text numberOfLines={1} ellipsizeMode="middle" style={{ color: c.muted, fontSize: 13 }}>{target?.custom_title || target?.title || watch.session}</Text>
        </View>
        <Text style={{ color: c.muted, fontSize: 12 }}>{clock(block.time)}</Text>
        {openSession && <ChevronRight size={16} color={c.muted} />}
      </Pressable>
      {!!watch.error && <Text selectable style={{ color: c.danger, paddingBottom: 12 }}>{watch.error}</Text>}
    </View>
  )
}

function ScheduledTask({ task }: { task: NonNullable<Turn['scheduled']> }) {
  const { c } = useTheme()
  const [expanded, setExpanded] = useState(false)
  return (
    <View>
      <Pressable accessibilityRole="button" disabled={!task.prompt} accessibilityState={{ expanded }}
        style={styles.watchRow} onPress={() => setExpanded(!expanded)}>
        <Clock size={16} color={c.muted} />
        <Text style={{ color: c.muted, flexShrink: 1 }}>{['已安排的任务', task.name, task.quiet && '无更新'].filter(Boolean).join(' · ')}</Text>
        {!!task.prompt && (expanded ? <ChevronUp size={15} color={c.muted} /> : <ChevronRight size={15} color={c.muted} />)}
      </Pressable>
      {expanded && !!task.prompt && <MarkdownView value={task.prompt} />}
    </View>
  )
}

function TurnRowBase({ turn, result, loadDetail, promptRefs, interaction }: {
  interaction?: string
  promptRefs?: PromptRefs
  turn: Turn
  result?: TurnResult
  loadDetail?: (key: string, signal: AbortSignal) => Promise<StoredTurn>
}) {
  const parts = useMemo(() => turnParts(turn), [turn])
  const at = traceAt(turn, parts.hidden, parts.final)
  const trace = <Trace key="trace" interaction={interaction} running={turn.running} turn={turn} hidden={[]} />
  const rows: ReactNode[] = []
  // Tool updates must not change the keys of the surrounding messages.
  const shownImages = new Set<string>()
  for (const block of parts.visible) {
    for (const part of block.parts ?? []) {
      if (part.type === 'image' && part.attachment_id) shownImages.add(part.attachment_id)
    }
  }
  if (turn.scheduled) rows.push(<ScheduledTask key="scheduled" task={turn.scheduled} />)
  let userIndex = 0
  let assistantIndex = 0
  turn.blocks.forEach((block, index) => {
    if (!parts.hidden.length && index === at) rows.push(trace)
    if (!parts.visible.has(block)) {
      if (index && !block.steps && !turn.blocks[index - 1].steps && !parts.visible.has(turn.blocks[index - 1])) return
      let end = index + 1
      while (!block.steps && end < turn.blocks.length && !turn.blocks[end].steps && !parts.visible.has(turn.blocks[end])) end++
      rows.push(<Trace key={'steps-' + index} turn={turn} running={turn.running && end === at} interaction={end === at ? interaction : undefined}
        hidden={turn.blocks.slice(index, end)} loadDetail={loadDetail} />)
      return
    }
    switch (block.kind) {
      case 'watch':
        rows.push(<WatchCard key={'watch-' + index} block={block} />)
        break
      case 'user': {
        const anchor = inputKey(turn.key, userIndex++)
        rows.push(<UserBlock key={anchor} anchor={anchor} promptRefs={promptRefs} block={block} turnID={turn.id} />)
        break
      }
      case 'assistant': {
        const turnID = block === parts.final ? turn.id : undefined
        const replyText = messageText(block.text, block.parts)
        rows.push(
          <View key={`assistant-${assistantIndex++}`} style={styles.assistant}>
            <MessageParts parts={block.parts} text={block.text ?? ''} turnID={turn.id} />
            <TurnResultsEntry
              turnID={turnID}
              result={turnID ? result : undefined}
              shownImages={shownImages}
              copyAction={replyText ? <MessageActions text={replyText} label="复制回复" /> : undefined}
              stamp={clock(block.time)}
              canShare={!turn.running}
            />
          </View>,
        )
        break
      }
      case 'error':
        rows.push(<ErrorBlock key={`error-${index}`} block={block} />)
        break
    }
  })
  if (!parts.hidden.length && at >= turn.blocks.length) rows.push(trace)
  if (turn.id && !parts.final) {
    rows.push(<TurnResultsEntry key="results" turnID={turn.id} result={result} shownImages={shownImages} />)
  }
  if (!rows.length) return null
  return <View style={styles.turn}>{rows}</View>
}

// A push keeps the earlier turns' events by reference, so comparing them
// skips a row whose content did not change — including the markdown behind it.
export const TurnRow = memo(
  TurnRowBase,
  (prev, next) =>
    prev.interaction === next.interaction && prev.promptRefs === next.promptRefs && prev.loadDetail === next.loadDetail &&
    prev.turn.running === next.turn.running && prev.result === next.result && sameEvents(prev.turn.events, next.turn.events),
)

// EchoRow is a message typed on the phone that the transcript has not caught
// up with yet, drawn where the real message will land.
export function EchoRow({ text, at, images, state, pending }: { text: string; at: string; images: DraftImage[]; state: string; pending?: boolean }) {
  const { c } = useTheme()
  return (
    <View style={styles.userWrap}>
      <View style={[styles.userBubble, { backgroundColor: c.bubble, gap: 5 }]}>
        {text ? <MarkdownView value={text} /> : null}
        <DraftImages images={images} inMessage />
      </View>
      <View style={styles.stampRow}>
        {pending ? <ActivityIndicator size="small" color={c.muted} /> : <Clock size={10} color={c.muted} strokeWidth={1.8} />}
        <Text accessibilityLiveRegion="polite" style={[styles.stamp, { color: c.muted }]}>{state} · {clock(at)}</Text>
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
  watch: { borderWidth: StyleSheet.hairlineWidth, borderRadius: 14, paddingHorizontal: 12, marginVertical: 6 },
  watchRow: { flexDirection: 'row', gap: 9, alignItems: 'center', minHeight: 44, paddingVertical: 10 },
  turn: {
    marginBottom: 20,
  },
  userWrap: {
    alignItems: 'flex-end',
    marginBottom: 12,
  },
  userBubble: {
    maxWidth: '88%',
    borderRadius: 12,
    borderBottomRightRadius: 4,
    paddingHorizontal: 14,
    paddingVertical: 10,
  },
  assistant: {
    gap: 4,
    marginBottom: 12,
  },
  stamp: {
    fontSize: 12,
    fontVariant: ['tabular-nums'],
  },
  stampRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    marginTop: 6,
  },
  trace: {
    marginBottom: 12,
  },
  traceHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    minHeight: 44,
    borderRadius: 8,
    paddingHorizontal: 6,
    paddingVertical: 5,
  },
  traceText: {
    fontSize: 13,
    lineHeight: 19,
  },
  traceBody: {
    marginStart: 12,
    borderStartWidth: StyleSheet.hairlineWidth,
    paddingStart: 8,
  },
  stepsLabel: {
    fontSize: 13,
    lineHeight: 19,
    paddingHorizontal: 6,
    paddingVertical: 4,
  },
  steps: {
    maxHeight: 240,
  },
  stepRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 8,
    minHeight: 44,
    borderRadius: 8,
    paddingVertical: 5,
    paddingHorizontal: 6,
  },
  stepSummary: {
    flex: 1,
    minWidth: 0,
  },
  stepLabel: {
    fontSize: 13,
    lineHeight: 18,
    fontWeight: '600',
  },
  stepText: {
    fontSize: 13,
    lineHeight: 18,
  },
  stepDetails: {
    paddingStart: 26,
    paddingEnd: 6,
    paddingBottom: 8,
    gap: 8,
  },
  stepBody: {
    fontSize: 13,
    lineHeight: 19,
  },
  details: {
    gap: 8,
  },
  blockLabel: {
    fontSize: 13,
    lineHeight: 19,
    fontWeight: '600',
  },
  detailLine: {
    fontSize: 13,
    lineHeight: 19,
  },
  monoText: {
    fontFamily: mono,
    fontSize: 13,
    lineHeight: 19,
    borderRadius: 6,
    padding: 10,
  },
  diff: {
    borderRadius: 6,
    paddingVertical: 8,
    paddingHorizontal: 10,
    gap: 1,
  },
  diffLine: {
    fontFamily: mono,
    fontSize: 13,
    lineHeight: 19,
  },
  collapse: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 4,
    minHeight: 44,
    minWidth: 44,
    borderRadius: 8,
    paddingVertical: 6,
    paddingHorizontal: 6,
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
    fontSize: 13,
    lineHeight: 19,
    fontWeight: '600',
  },
  errorBody: {
    fontSize: 13,
    lineHeight: 19,
  },
  usage: {
    fontSize: 11,
    textAlign: 'center',
    marginVertical: 8,
  },
})
