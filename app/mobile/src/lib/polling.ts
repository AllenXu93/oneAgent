import { useCallback, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react'
import { AppState } from 'react-native'

import { createSingleFlight } from './singleFlight'

function subscribeForeground(notify: () => void) {
  const subscription = AppState.addEventListener('change', notify)
  return () => subscription.remove()
}

function foregroundSnapshot() {
  return AppState.currentState === 'active'
}

export function useAppForeground() {
  return useSyncExternalStore(subscribeForeground, foregroundSnapshot, foregroundSnapshot)
}

export function useSingleFlight<Args extends unknown[]>(
  key: string | object,
  enabled: boolean,
  work: (signal: AbortSignal, ...args: Args) => Promise<void>,
  afterCurrent?: (...args: Args) => boolean,
) {
  const latest = useRef({ key, enabled, work })
  const [flight] = useState(createSingleFlight)
  useLayoutEffect(() => { latest.current = { key, enabled, work } }, [key, enabled, work])
  useLayoutEffect(() => () => flight.cancel(), [enabled, key, flight])
  return useCallback((...args: Args) => {
    if (!enabled || !latest.current.enabled || latest.current.key !== key) return Promise.resolve()
    return flight.run(signal => latest.current.work(signal, ...args), afterCurrent?.(...args) ? 'after' : 'join')
  }, [afterCurrent, enabled, flight, key])
}
