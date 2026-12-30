import { Agent } from '@earendil-works/pi-agent-core'
import { UserError } from './errors.js'

function failure(message, timeout) {
  const reason = message?.stopReason
  const detail = message?.errorMessage || ''
  if (timeout) return '本次查询超时，请指定日期或机器后重试。'
  if (reason === 'aborted') return '本次查询已中止。'
  if (reason === 'length' || /context.length|too many tokens/i.test(detail))
    return '模型上下文或输出已达上限，请缩小查询范围。'
  if (/\b(401|403)\b/.test(detail)) return '模型鉴权失败，请检查密钥和模型访问权限。'
  if (/\b429\b/.test(detail)) return '模型服务限流或额度用尽，请稍后重试。'
  if (/\b(404|400)\b/.test(detail)) return '模型服务拒绝了请求，请检查接口地址、模型名和参数。'
  if (reason === 'toolUse') return '查询次数已达上限，请指定机器或会话。'
  return '模型服务没有返回完整答复，请稍后重试。'
}

// Finish a tool batch before removing tools. Pi declares the change in the
// next request so the last assistant tool call always has matching results.
export async function runTurn({
  config,
  initialState,
  prompt,
  observe,
  proposal = () => null,
  progress = () => {},
  signal,
  hooks,
  meta,
  checkpoint,
  interrupt,
  deadline = 180000,
  summarizeAfter = 90000,
  maxRounds = 5,
  maxCalls = 8,
}) {
  const start = Date.now()
  let calls = 0,
    rounds = 0,
    closing = false,
    expired = false
  let committed = 0,
    checkpointError
  const close = () => calls >= maxCalls || rounds >= maxRounds || Date.now() - start >= summarizeAfter
  const agent = new Agent({
    initialState,
    streamFn: config.streamFn,
    toolExecution: 'sequential',
    beforeToolCall: async ({ toolCall }) => {
      if (proposal() || interrupt?.() || signal?.aborted) return { block: true, reason: '本轮已经结束' }
      if (closing || calls >= maxCalls)
        return { block: true, reason: '本轮工具预算已用完，请根据已有证据总结。' }
      calls++
      if ((await hooks?.fire('beforeTool', { ...meta, tool: toolCall.name })) === false)
        return { block: true, reason: 'Hook 禁止此工具调用' }
      progress('查询中 · 第 ' + calls + ' 次工具调用')
    },
    afterToolCall: async ({ toolCall, isError }) => {
      await hooks?.fire('afterTool', { ...meta, tool: toolCall.name, ok: !isError })
    },
    finishTurn: async ({ toolResults, message, newMessages }) => {
      if (checkpoint && ['toolUse', 'stop'].includes(message.stopReason)) {
        const reply =
          !toolResults.length &&
          message.content
            .filter((p) => p.type === 'text')
            .map((p) => p.text)
            .join('\n')
            .trim()
        const final = proposal() ? { proposal: proposal() } : interrupt?.() || (reply && { reply })
        try {
          checkpoint(newMessages.slice(committed), final)
        } catch (error) {
          checkpointError = error
          return { action: 'end' }
        }
        committed = newMessages.length
      }
      if (interrupt?.()) return { action: 'end' }
      rounds++
      if (closing || proposal()) return { action: 'end' }
      if (toolResults.length) progress('已完成 ' + calls + ' 次查询，正在分析')
    },
    prepareNextTurnWithContext: ({ context }) => {
      if (!close()) return
      closing = true
      progress('正在汇总已核实的结果')
      return {
        context: { ...context, tools: [] },
        messages: [
          {
            role: 'user',
            timestamp: Date.now(),
            content: '查询阶段已结束。根据已有工具结果直接给出简短结论，明确未覆盖范围，不再调用工具。',
          },
        ],
      }
    },
  })
  const unsubscribe = observe && agent.subscribe(observe)
  const abort = () => agent.abort()
  signal?.addEventListener('abort', abort, { once: true })
  const timer = setTimeout(() => {
    expired = true
    agent.abort()
  }, deadline)
  try {
    signal?.throwIfAborted()
    progress('等待模型回复')
    await agent.prompt(prompt)
    if (checkpointError) throw checkpointError
    if (interrupt?.()) return interrupt()
    if (proposal()) return { proposal: proposal() }
    const last = agent.state.messages.at(-1)
    const reply =
      last?.role === 'assistant' &&
      last.stopReason === 'stop' &&
      last.content
        .filter((p) => p.type === 'text')
        .map((p) => p.text)
        .join('\n')
        .trim()
    if (reply) return { reply }
    // Never log prompts, tool results, URLs, credentials, or provider response bodies.
    const reason = ['length', 'aborted', 'error', 'toolUse', 'stop'].includes(last?.stopReason)
      ? last.stopReason
      : 'unknown'
    console.warn('assistant turn', JSON.stringify({ reason, expired, calls, rounds, ms: Date.now() - start }))
    throw new UserError(failure(last, expired))
  } finally {
    unsubscribe?.()
    observe?.()
    clearTimeout(timer)
    signal?.removeEventListener('abort', abort)
  }
}
