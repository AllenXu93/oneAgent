/** Share one in-flight request until it settles or its owner is no longer active. */
export function createSingleFlight() {
  let current: { controller: AbortController; done: Promise<void> } | undefined
  return {
    run(work: (signal: AbortSignal) => Promise<void>): Promise<void> {
      if (current) return current.done
      const controller = new AbortController()
      const done = Promise.resolve().then(() => {
        if (!controller.signal.aborted) return work(controller.signal)
      }).finally(() => {
        if (current?.controller === controller) current = undefined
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
