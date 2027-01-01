import type { MessagePart } from './results'

// For cached transcripts and older gateways that lack the driver projection.
// Only a complete Codex reply envelope qualifies, never a quoted example.
export function legacyReply(value: string): string {
  const match = /^<send_user_message_question_reply>([\s\S]*)<\/send_user_message_question_reply>$/.exec(value.trim())
  if (!match) return value
  try {
    const items = JSON.parse(match[1].replace(
      /("questionItemId"\s*:\s*)"\["request_user_input_async",\s*"(call_[a-zA-Z0-9_-]+)",\s*([0-9]+)\]"/g,
      '$1"[\\"request_user_input_async\\",\\"$2\\",$3]"',
    ))
    if (!Array.isArray(items) || !items.length || !items.every(item =>
      [item?.questionItemId, item?.question, item?.answer].every(x => typeof x === 'string' && x.trim()))) return value
    return items.map(item => '> ' + item.question.trim().replaceAll('\n', '\n> ') + '\n\n' + item.answer).join('\n\n')
  } catch {
    return value
  }
}

export function messageText(text?: string, parts?: MessagePart[]) {
  return parts?.flatMap(p => p.type === 'text' && p.text ? [p.text] : []).join('\n\n') || text || ''
}
