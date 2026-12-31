type Work = (signal: AbortSignal) => Promise<void>

/** Polls share a read. A write receipt needs a read started after that write. */
export function createSingleFlight() {
  let current: { controller: AbortController; done: Promise<void>; next?: Work } | undefined
  return {
    run(work: Work, mode: 'join' | 'after' = 'join'): Promise<void> {
      if (current) {
        if (mode === 'after') current.next = work
        return current.done
      }
      const controller = new AbortController()
      const done = Promise.resolve().then(async () => {
        try {
          let next: Work | undefined = work
          while (next && !controller.signal.aborted) {
            await next(controller.signal)
            if (current?.controller !== controller) return
            next = current.next
            current.next = undefined
          }
        } finally {
          if (current?.controller === controller) current = undefined
        }
      })
      current = { controller, done }
      return done
    },
    cancel() {
      current?.controller.abort()
      current = undefined
    },
  }
}
