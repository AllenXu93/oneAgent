export const visibleAssistant: { current: { thread: string; scope: string; host?: string } | null } = { current: null }

const kinds = ['report', 'attention', 'alarm'] as const
export type AssistantTarget = {
  assistant_host?: string
  assistant_id: string
  assistant_scope: string
  alert_id: string
  alert_kind: typeof kinds[number]
}

export function validAssistantID(value: unknown): value is string {
  return typeof value === 'string' && /^[a-zA-Z0-9_-]{8,100}$/.test(value)
}

export function assistantTarget(data: unknown): AssistantTarget | undefined {
  if (!data || typeof data !== 'object') return
  const { assistant_host, assistant_id, assistant_scope, alert_id, alert_kind } = data as AssistantTarget
  if (assistant_host !== undefined && !validAssistantID(assistant_host)) return
  if (!validAssistantID(assistant_id) || !validAssistantID(assistant_scope) || typeof alert_id !== 'string' ||
      !/^[1-9][0-9]{0,15}$/.test(alert_id) || !Number.isSafeInteger(Number(alert_id)) || !kinds.includes(alert_kind)) return
  return { ...(assistant_host ? { assistant_host } : {}), assistant_id, assistant_scope, alert_id, alert_kind }
}

export function boundAssistant(data: unknown, scope: string, device?: string) {
  const target = assistantTarget(data)
  if (!scope || !target) return
  const { local_scope, device_id } = data as Record<string, unknown>
  if (local_scope !== undefined) return local_scope === scope && device_id === undefined ? target : undefined
  return device && device === device_id ? target : undefined
}

export function assistantFeed() {
  const seen = new Set<string>()
  return (target: AssistantTarget, scope: string) => {
    const key = (target.assistant_host || '') + ':' + target.assistant_scope + ':' + target.alert_id
    if (seen.has(key)) return false
    seen.add(key)
    if (seen.size > 256) seen.delete(seen.values().next().value!)
    const visible = visibleAssistant.current
    return visible?.scope !== scope || visible.thread !== target.assistant_id || (visible.host || '') !== (target.assistant_host || '')
  }
}

export function assistantLabel(target: AssistantTarget) {
  return 'oneAgent · ' + ({ report: '助理有新汇报', attention: '助理需要你跟进', alarm: '助理闹钟' })[target.alert_kind]
}
