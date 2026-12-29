import { useFocusEffect } from 'expo-router'
import { useCallback, useRef, useState } from 'react'
import { api, ApiError, errorMessage, refOf, type Session } from './api'

type Options = Parameters<typeof api.searchSessions>[2]
type Page = Awaited<ReturnType<typeof api.searchSessions>>

export function useSessionSearch(gateway: string, token: string, scope: string, options: Options) {
  const { q, machine, engine, active, messages } = options
  const [attempt, setAttempt] = useState(0)
  const retry = useCallback(() => setAttempt(value => value + 1), [])
  const key = JSON.stringify([scope, q, machine, engine, active, messages, attempt])
  const [state, setState] = useState<{ key: string; page?: Page; error?: string; loading?: boolean }>()
  const controller = useRef<AbortController | null>(null)
  const fetching = useRef(false)
  const completed = useRef('')

  useFocusEffect(useCallback(() => {
    if (!scope || !q) return
    const next = new AbortController()
    controller.current = next
    fetching.current = false
    let debounce: ReturnType<typeof setTimeout> | undefined
    if (completed.current === key) {
      // Leave already loaded pages in place when coming back from a conversation.
      setState(previous => previous?.key === key && previous.loading ? { ...previous, loading: false } : previous)
    } else {
      debounce = setTimeout(() => {
        void api.searchSessions(gateway, token, { q, machine, engine, active, messages }, next.signal).then(page => {
          if (next.signal.aborted) return
          completed.current = key
          setState({ key, page })
        }).catch(error => {
          if (next.signal.aborted) return
          const status = error instanceof ApiError ? error.status : 0
          const message = messages
            ? [404, 405, 501].includes(status)
              ? '当前网关不支持消息内容搜索，请升级网关或切换到“会话”。'
              : '消息搜索失败。' + errorMessage(error)
            : [400, 404].includes(status)
              ? '此网关暂不支持历史搜索，已显示近期匹配会话。'
              : '历史搜索失败，已显示近期匹配会话。' + errorMessage(error)
          completed.current = key
          setState({ key, error: message })
        })
      }, 250)
    }
    return () => {
      clearTimeout(debounce)
      next.abort()
      if (controller.current === next) {
        controller.current = null
        if (messages) {
          completed.current = ''
          setState(previous => previous?.key === key ? undefined : previous)
        }
      }
    }
  }, [key, scope, q, machine, engine, active, messages, gateway, token]))

  const current = state?.key === key ? state : undefined

  async function more() {
    const after = current?.page?.next_cursor
    const request = controller.current
    if (!after || !request || request.signal.aborted || fetching.current) return
    fetching.current = true
    setState(previous => previous?.key === key ? { ...previous, loading: true, error: undefined } : previous)
    try {
      const next = await api.searchSessions(gateway, token, { q, machine, engine, active, messages, after }, request.signal)
      if (request.signal.aborted) return
      setState(previous => {
        if (previous?.key !== key || !previous.page) return previous
        const sessions = new Map<string, Session>()
        for (const row of [...previous.page.sessions, ...next.sessions]) sessions.set(refOf(row), row)
        const hits = next.hits && [...new Map([...(previous.page.hits ?? []), ...next.hits]
          .map(hit => [hit.id, hit])).values()]
        const next_cursor = next.next_cursor === after ? '' : next.next_cursor
        return { key, page: { hits, next_cursor, sessions: [...sessions.values()] } }
      })
    } catch (error) {
      if (!request.signal.aborted) {
        setState(previous => previous?.key === key ? { ...previous, loading: false, error: errorMessage(error) } : previous)
      }
    } finally {
      if (controller.current === request) fetching.current = false
    }
  }

  return { page: current?.page, error: current?.error, loading: !!scope && !!q && (!current || !!current.loading), more, retry }
}
