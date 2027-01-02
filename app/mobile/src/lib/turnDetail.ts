import type { PromptDisplay, SessionWatch } from './api'
import type { MessagePart } from './results'
import { turnError, type TurnBlock, type TurnTool } from './turns.ts'
import { waitingMessage } from './sendFailure.ts'

export interface StoredTurn {
  key: string
  blocks: {
    kind: TurnBlock['kind'] | 'compact' | 'writer_wait'
    watch?: SessionWatch
    ts: string
    message_id?: string
    notice_kind?: string
    user_display?: PromptDisplay
    text?: string
    error?: string
    error_kind?: string
    parts?: MessagePart[]
    tool?: Omit<TurnTool, 'callId'> & {
      call_id: string
      output_parts?: MessagePart[]
      output_bytes?: number
      old_text?: string
      new_text?: string
    }
  }[]
}

export function detailBlocks(detail: StoredTurn): TurnBlock[] {
  return (detail.blocks ?? []).map(({ kind, notice_kind, text, ts, tool, parts, error, error_kind, user_display, watch }): TurnBlock => {
    if (kind === 'error') return turnError(ts, error || text || '', error_kind)
    if (kind === 'writer_wait') return { kind: 'notice', time: ts, text: waitingMessage, waitingForWriter: true }
    return {
      kind: kind === 'compact' ? 'notice' : kind,
      ...(notice_kind === 'computer_complete' && { computerComplete: true }),
      ...(watch && { watch }),
      ...(user_display && { display: user_display }),
      time: ts, text: error || text, parts: parts ?? tool?.output_parts,
      tool: tool && { ...tool, callId: tool.call_id, oldText: tool.old_text, newText: tool.new_text, outputBytes: tool.output_bytes },
    }
  })
}
