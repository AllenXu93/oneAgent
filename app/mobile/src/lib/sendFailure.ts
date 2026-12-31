// Older receipts and folded history carry only the engine's message.
// Apply this only to explicit failures, never to an ambiguous POST timeout.
export function writerConflict(message: string, kind?: string): boolean {
  if (kind) return kind === 'busy'
  return /\b(?:session|conversation) (?:is )?(?:already |currently )?(?:in use|busy)\b/i.test(message) ||
    /\bsession(?: \S+)? is already (?:running|being controlled)|may still run elsewhere/i.test(message) ||
    /already has an active (?:writer|session)|another writer is active|already in use by another/i.test(message) ||
    /(?:locked|held|being used) by another process|another process is (?:using this session|writing)/i.test(message) ||
    /等待 .*释放写入权超时|会话.{0,8}(?:被占用|正在使用中|仍在执行)/.test(message)
}

export const busyMessage = '会话正被占用，请等当前任务结束后再试。'
export const waitingMessage = '正在等当前任务结束，无需重发。'

export function rejectedMessage(reason: string): string {
  if (/already being controlled/i.test(reason)) return '消息未发送。其他终端正在控制这个会话，请退出该终端后再试。'
  if (/session is cancelled/i.test(reason)) return '消息未发送。会话已取消，请新建对话后再试。'
  if (writerConflict(reason)) return '消息未发送。' + busyMessage
  if (/machine.*(?:offline|not connected)|no heartbeat/i.test(reason)) {
    return '消息未发送。目标机器离线，请等它重新连接后再试。'
  }
  if (/control permission|control is disabled|commands (?:are )?disabled|forbidden/i.test(reason)) {
    return '消息未发送。请检查网关令牌的控制权限和目标机器的远程控制设置。'
  }
  return '消息未发送。' + reason
}
