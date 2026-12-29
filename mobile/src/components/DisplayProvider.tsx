import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { readSecret, writeSecret } from '@/lib/storage'
import { defaults, DisplayContext, type Display } from '@/lib/theme'

// Only device appearance lives here. Never persist searches or session IDs.
const key = 'oneagent.display.v1'

export function DisplayProvider({ children }: { children: ReactNode }) {
  const [display, setDisplay] = useState(defaults)
  const [saveError, setSaveError] = useState(false)
  const current = useRef(defaults)
  const writing = useRef(Promise.resolve())

  useEffect(() => {
    let alive = true
    void readSecret(key).then(raw => {
      if (!raw || !alive || current.current !== defaults) return
      const saved: Partial<Display> = JSON.parse(raw)
      current.current = {
        theme: saved.theme === 'light' || saved.theme === 'dark' ? saved.theme : 'system',
        density: saved.density === 'compact' ? 'compact' : 'regular',
        size: saved.size === 15 || saved.size === 18 ? saved.size : 16,
      }
      setDisplay(current.current)
    }).catch(() => {})
    return () => { alive = false }
  }, [])

  const update = useCallback((change: Partial<Display>) => {
    const next = { ...current.current, ...change }
    current.current = next
    setDisplay(next)
    writing.current = writing.current.then(() => writeSecret(key, JSON.stringify(next)))
      .then(() => setSaveError(false), () => setSaveError(true))
  }, [])
  const value = useMemo(() => ({ display, update, saveError }), [display, update, saveError])
  return <DisplayContext.Provider value={value}>{children}</DisplayContext.Provider>
}
