import { normalizeContext } from '@earendil-works/pi-ai'

// No tools, previous assistant answers or mutable session prefix. This is
// deliberately outside the conversation loop and cannot execute operations.
export async function isolatedText(config, systemPrompt, input, signal, timeout = 30000) {
  const deadline = AbortSignal.timeout(timeout)
  const guard = signal ? AbortSignal.any([signal, deadline]) : deadline
  const context = normalizeContext({
    systemPrompt,
    messages: [{ role: 'user', timestamp: Date.now(), content: JSON.stringify(input) }],
  })
  try {
    const stream = await config.streamFn(config.model, context, {
      signal: guard,
      ...(config.model.thinkingLevelMap?.low ? { reasoning: 'low' } : {}),
    })
    const result = await stream.result()
    if (!guard.aborted && result?.stopReason === 'stop')
      return result.content
        .filter((p) => p.type === 'text')
        .map((p) => p.text)
        .join('')
        .trim()
  } catch {
    // Provider errors may contain private configuration.
  }
  return null
}
