import { excerpt } from './excerpt.js'
// Only shorten the presentation of session reports. The original Markdown
// stays available for exact references, copy, replay and agent context.
const report =
  /history_msg_[\da-f]{12,}|(?:codex|claude|agy):[\da-f-]{24,}|(?:updated_at|started_at|input_required|in_progress)[\s\x60]|partial=true|(?:\n|^)(?:#{1,4} )?核对依据[：:]?\n/i
const status = {
  updated_at: '最后更新',
  started_at: '开始时间',
  in_progress: '进行中',
  input_required: '需要回复',
  'partial=true': '仅核对部分消息',
}
export function readingView(reply, question) {
  if (
    !report.test(reply) ||
    reply.includes('\x60\x60\x60') ||
    /原文|原始|完整引用|字段|正则|JSON|(?:session|turn)[_ ]?id/i.test(question)
  )
    return ''
  const [body, ...notes] = reply.split(/\n+(?:#{1,4} )?核对依据[：:]?\n/)
  let text = body
    .replace(
      /\x60?([a-z0-9_.-]{1,60}):(codex|claude|agy):[\da-f-]{24,}(?:#[^@\s\x60]+)?(?: @ ([^ \x60\n]+))?\x60?/gi,
      (_, machine, engine, stamp) =>
        [machine, engine, stamp?.match(/\d\d:\d\d(?::\d\d)?/)?.[0]].filter(Boolean).join(' · '),
    )
    .replace(/(?:[,，]\s*)?(?:turn(?:_id)?\s*[：:=]?\s*)?\x60?history_msg_[\da-f]{12,}\x60?/gi, '')
    .replace(
      /\x60?(updated_at|started_at|in_progress|input_required|partial=true)\x60?/g,
      (_, k) => status[k],
    )
    .replace(/\x60(\/Users\/[^/\s\x60]+\/(?:[^/\s\x60]+\/)*([^/\s\x60]+))\x60/g, (raw, path, base) =>
      /^[\w.-]+\.[\w-]{1,10}$/.test(base) && !/[()<>\\]/.test(path) ? '[' + base + '](' + path + ')' : raw,
    )
    .replace(
      /(?:^|[ \n]+)\*\*(当前进展|待确认\/下一步|下一步|需要你确认|需要你处理|阻塞点)[：:]\*\*\s*/gm,
      '\n\n**$1**\n\n',
    )
    .replace(/([。！])\s*(读取结果\s*仅核对部分消息)/g, '$1\n\n$2')
    .replace(/(^|\n)(?:- |\* )?\*\*(进行中|待回答|待确认|已完成)[：:]\*\*\s*/g, '$1### $2 · ')
    .replace(/(### [^\n]+)\n[ \t]+/g, '$1\n\n')
    .replace(/[ \t]+\n/g, '\n')
    .replace(/（\s*）/g, '')
    .trim()
  if (
    text &&
    notes.some((n) => /部分|节选|未读完|离线|不可用|心跳未知/.test(n)) &&
    !/部分|节选|未读完|离线|不可用|心跳未知/.test(text)
  )
    text += '\n\n> 部分记录未能完整核对，详见原文。'
  return text && text !== reply ? text : ''
}
export function preview(value, limit = 90) {
  if (
    typeof value !== 'string' ||
    /bearer\s|authorization|api[_-]?key|password|secret|token\b|密钥|密码|sk-[\w-]+|:\/\/[^/\s]*@/i.test(
      value,
    )
  )
    return ''
  const text = value
    .replace(/\[([^\]]+)\]\([^)]+\)/g, '$1')
    .replace(/\S+:(?:codex|agy|claude):\S+|history_msg_\w+|[a-zA-Z0-9_+-]{32,}/g, '')
    .replace(/[*#\x60>|]+/g, '')
    .replace(/[\p{Cc}\p{Cf}\s]+/gu, ' ')
    .trim()
  return limit === 90 ? text.slice(0, 90) : excerpt(text, limit)
}
