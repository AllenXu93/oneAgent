import { useCallback, useEffect, useState } from 'react'

import { api, ApiError, errorMessage, type Ref } from './api'
import { useSingleFlight } from './polling'
import type { TurnResultUpdate } from './results'
import { completeReply, mergeSummary, type SummaryHistory, type SummaryRow } from './summary'

// A newer transcript can arrive while the previous summary is in flight.
// Coalesce such invalidations into one read started after that response.
const afterCurrent = () => true

interface Options {
  enabled: boolean
  authorized: boolean
  gateway: string
  token: string
  ref: Ref
  settledCursor?: number
  onResults: (updates: TurnResultUpdate[]) => void
  onDenied: (error: ApiError) => void
}

function denied(error: unknown): error is ApiError {
  return error instanceof ApiError && [401, 403, 404].includes(error.status)
}

export function useSummaryHistory({
  enabled, authorized, gateway, token, ref, settledCursor, onResults, onDenied,
}: Options) {
  const [history, setHistory] = useState<SummaryHistory>()
  const [fallback, setFallback] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const active = enabled && authorized
  if (!authorized && history) setHistory(undefined)
  if (!active && busy) setBusy(false)

  const refresh = useSingleFlight(ref, active, async signal => {
    try {
      const page = await api.summary(gateway, token, ref, 0, signal)
      if (signal.aborted) return
      setHistory(current => mergeSummary(current, page))
      setFallback(false)
      if (page.result_summaries) onResults(page.result_summaries)
    } catch (caught) {
      if (signal.aborted) return
      if (denied(caught)) onDenied(caught)
      else setFallback(true)
    }
  }, afterCurrent)
  useEffect(() => { void refresh() }, [refresh])

  // One catch-up after a turn settles. Deltas and individual tool calls
  // continue through the live watch without re-reading history.
  const behind = history && settledCursor !== undefined && settledCursor !== history.next
  useEffect(() => {
    if (behind) void refresh()
  }, [behind, settledCursor, refresh])

  const older = useSingleFlight(ref, active, async signal => {
    const before = history?.before
    if (!before) return
    setBusy(true)
    setError('')
    try {
      const page = await api.summary(gateway, token, ref, before, signal)
      if (signal.aborted) return
      if (page.previous_cursor === before) throw new Error('更早消息的分页位置无效')
      setHistory(current => current && mergeSummary(current, page, before))
      if (page.result_summaries) onResults(page.result_summaries)
    } catch (caught) {
      if (signal.aborted) return
      if (denied(caught)) onDenied(caught)
      else if (caught instanceof ApiError && caught.status === 409) {
        setHistory(undefined)
        await refresh()
      } else setError(errorMessage(caught))
    } finally {
      if (!signal.aborted) setBusy(false)
    }
  })

  const detail = useCallback(async (row: SummaryRow, signal: AbortSignal) => {
    try {
      const turn = await api.turn(gateway, token, ref, row.key, signal)
      if (signal.aborted) return
      if (!row.reply_truncated) return turn
      const full = completeReply(row, turn)
      // A prepend keeps the original row, a newer summary replaces it.
      setHistory(current => current && current.rows.includes(row)
        ? { ...current, rows: current.rows.map(item => item === row ? full : item) }
        : current)
    } catch (caught) {
      if (!signal.aborted && denied(caught) && caught.status !== 404) onDenied(caught)
      throw caught
    }
  }, [gateway, token, ref, onDenied])

  return { history, pending: !history && !fallback, older, busy, error, refresh, detail }
}
