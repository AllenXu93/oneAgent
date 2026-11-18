import { memo, useState, type ReactNode } from 'react'
import { Pressable, StyleSheet, Text, View } from 'react-native'
import { ChevronRight, Clock, TriangleAlert } from 'lucide-react-native'

import type { TranscriptEvent } from '@/lib/api'
import { clock, toolState } from '@/lib/format'
import { mono, radius, useTheme, type Palette } from '@/lib/theme'
import { MarkdownView } from './MarkdownView'

const outputLimit = 20_000

function clipped(text?: string): string {
  if (!text) return ''
  if (text.length <= outputLimit) return text
  return text.slice(0, outputLimit) + `\n… 已截断 ${text.length - outputLimit} 字符`
}

function pretty(value: unknown): string {
  if (value == null) return ''
  try {
    return clipped(JSON.stringify(value, null, 2) ?? '')
  } catch {
    return clipped(String(value))
  }
}

function stateColor(c: Palette, state: string): string {
  switch (state) {
    case '完成':
      return c.success
    case '失败':
      return c.danger
    case '进行中':
      return c.warning
    default:
      return c.muted
  }
}

interface FoldProps {
  title: string
  meta?: string
  state?: string
  failed?: boolean
  children?: ReactNode
}

function Fold({ title, meta, state, failed, children }: FoldProps) {
  const { c } = useTheme()
  const [open, setOpen] = useState(false)
  return (
    <View
      style={[
        styles.card,
        { backgroundColor: c.sidebar, borderColor: failed ? c.danger : c.border },
      ]}
    >
      <Pressable
        onPress={() => setOpen((value) => !value)}
        style={styles.cardHead}
        accessibilityRole="button"
        accessibilityState={{ expanded: open }}
      >
        <ChevronRight
          size={14}
          color={c.muted}
          strokeWidth={1.8}
          style={{ transform: [{ rotate: open ? '90deg' : '0deg' }] }}
        />
        <Text style={[styles.toolName, { color: c.text }]} numberOfLines={1}>
          {title}
        </Text>
        {meta ? (
          <Text style={[styles.toolMeta, { color: c.muted }]} numberOfLines={1}>
            {meta}
          </Text>
        ) : (
          <View style={{ flex: 1 }} />
        )}
        {state ? (
          <Text style={[styles.toolState, { color: stateColor(c, state) }]}>{state}</Text>
        ) : null}
      </Pressable>
      {open && children ? <View style={styles.cardBody}>{children}</View> : null}
    </View>
  )
}

function Block({ label, text }: { label?: string; text: string }) {
  const { c } = useTheme()
  if (!text) return null
  return (
    <View style={{ gap: 4 }}>
      {label ? <Text style={[styles.blockLabel, { color: c.muted }]}>{label}</Text> : null}
      <Text selectable style={[styles.monoText, { color: c.text, backgroundColor: c.canvas }]}>
        {text}
      </Text>
    </View>
  )
}

// A push replaces one event at a time, so the rows above it can keep their
// props and skip the re-render, including the markdown parse behind them.
export const EventRow = memo(function EventRow({ event }: { event: TranscriptEvent }) {
  const { c } = useTheme()

  switch (event.type) {
    case 'user':
      return (
        <View style={styles.userWrap}>
          <View style={[styles.userBubble, { backgroundColor: c.bubble }]}>
            <Text selectable style={[styles.body, { color: c.text }]}>
              {event.text}
            </Text>
          </View>
          <View style={styles.stampRow}>
            {event.pending ? (
              <Clock size={10} color={c.muted} strokeWidth={1.8} />
            ) : null}
            <Text style={[styles.stamp, { color: c.muted }]}>
              {event.pending ? `发送中 · ${clock(event.ts)}` : clock(event.ts)}
            </Text>
          </View>
        </View>
      )

    case 'assistant':
      if (!event.text) return null
      return (
        <View style={styles.assistant}>
          <MarkdownView value={event.text} />
          <Text style={[styles.stamp, { color: c.muted }]}>{clock(event.ts)}</Text>
        </View>
      )

    case 'thinking':
      return (
        <Fold title="思考">
          <Text selectable style={[styles.thinking, { color: c.muted }]}>
            {clipped(event.text)}
          </Text>
        </Fold>
      )

    case 'tool': {
      const state = toolState(event.text)
      return (
        <Fold
          title={event.tool || 'tool'}
          meta={event.summary || event.command || event.path || ''}
          state={state}
          failed={event.is_error || state === '失败'}
        >
          <Block label="命令" text={clipped(event.command)} />
          <Block label="输出" text={clipped(event.output)} />
        </Fold>
      )
    }

    case 'tool_use':
      return (
        <Fold
          title={event.tool || 'tool'}
          meta={event.summary || event.command || event.path || ''}
          state={event.is_error ? '失败' : '进行中'}
          failed={event.is_error}
        >
          <Block label="命令" text={clipped(event.command)} />
          <Block label="路径" text={event.path ?? ''} />
          <Block label="参数" text={pretty(event.input)} />
        </Fold>
      )

    case 'tool_result':
      return (
        <Fold
          title={event.tool || 'result'}
          meta={event.summary}
          state={event.is_error ? '失败' : '完成'}
          failed={event.is_error}
        >
          <Block label="输出" text={clipped(event.output)} />
        </Fold>
      )

    case 'error':
      return (
        <View style={[styles.error, { borderColor: c.danger }]}>
          <TriangleAlert size={14} color={c.danger} strokeWidth={1.8} />
          <Text selectable style={[styles.body, { color: c.danger, flex: 1 }]}>
            {event.text}
          </Text>
        </View>
      )

    case 'notice':
    case 'input_request':
      return (
        <View style={styles.noticeWrap}>
          <Text style={[styles.notice, { color: c.muted, backgroundColor: c.bubble }]}>
            {event.text}
          </Text>
        </View>
      )

    case 'usage':
      return null

    default:
      if (!event.text) return null
      return (
        <View style={styles.noticeWrap}>
          <Text style={[styles.notice, { color: c.muted }]}>{event.text}</Text>
        </View>
      )
  }
})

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
  return (
    <Text style={[styles.usage, { color: c.muted }]}>{parts.join(' · ')}</Text>
  )
}

const styles = StyleSheet.create({
  userWrap: {
    alignItems: 'flex-end',
    marginBottom: 12,
  },
  userBubble: {
    maxWidth: '88%',
    borderRadius: 12,
    borderBottomRightRadius: 4,
    paddingHorizontal: 12,
    paddingVertical: 9,
  },
  assistant: {
    marginBottom: 12,
  },
  body: {
    fontSize: 15,
    lineHeight: 22,
  },
  stamp: {
    fontSize: 11,
  },
  stampRow: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 3,
    marginTop: 4,
  },
  card: {
    borderWidth: StyleSheet.hairlineWidth,
    borderRadius: radius,
    marginBottom: 8,
    overflow: 'hidden',
  },
  cardHead: {
    flexDirection: 'row',
    alignItems: 'center',
    gap: 6,
    paddingHorizontal: 10,
    paddingVertical: 8,
  },
  toolName: {
    fontSize: 13,
    fontWeight: '600',
    maxWidth: '40%',
  },
  toolMeta: {
    flex: 1,
    fontSize: 12,
    fontFamily: mono,
  },
  toolState: {
    fontSize: 11,
  },
  cardBody: {
    paddingHorizontal: 10,
    paddingBottom: 10,
    gap: 8,
  },
  blockLabel: {
    fontSize: 11,
  },
  monoText: {
    fontFamily: mono,
    fontSize: 12,
    lineHeight: 17,
    borderRadius: 6,
    padding: 8,
  },
  thinking: {
    fontSize: 13,
    lineHeight: 20,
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
  noticeWrap: {
    alignItems: 'center',
    marginBottom: 8,
  },
  notice: {
    fontSize: 12,
    lineHeight: 18,
    textAlign: 'center',
    borderRadius: 8,
    paddingHorizontal: 10,
    paddingVertical: 5,
    overflow: 'hidden',
  },
  usage: {
    fontSize: 11,
    textAlign: 'center',
    marginVertical: 8,
  },
})
