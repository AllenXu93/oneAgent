import { Redirect, useLocalSearchParams } from 'expo-router'
import { AssistantPanel } from '@/components/AssistantPanel'
import { useAuth } from '@/lib/auth'
import { validAssistantID } from '@/lib/assistantAlerts'
import { notificationScope } from '@/lib/completionDevice'

export default function AssistantScreen() {
  const { gateway, token, changingConnection } = useAuth()
  const params = useLocalSearchParams<{ mode?: string; thread_id?: string; notification_scope?: string; assistant_scope?: string }>()
  if (changingConnection) return null
  if (!token) return <Redirect href="/settings" />
  const scope = notificationScope(gateway, token)
  const { thread_id, assistant_scope } = params
  if (thread_id != null || params.notification_scope != null) {
    if (params.notification_scope !== scope || !validAssistantID(thread_id) || !validAssistantID(assistant_scope))
      return <Redirect href="/" />
    return <AssistantPanel key={scope + assistant_scope + thread_id} gateway={gateway} token={token}
      initial={{ op: 'open', thread_id, scope: assistant_scope }} />
  }
  return <AssistantPanel key={scope} gateway={gateway} token={token} settings={params.mode === 'settings'} />
}
