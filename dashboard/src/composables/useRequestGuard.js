import { onUnmounted } from 'vue'

/**
 * Keep async UI reads from applying a response after a newer interaction has
 * already selected a different resource (or after the component unmounted).
 * The request itself is intentionally not cancelled: the API may still be
 * useful to the server, but only the latest mounted view may update state.
 */
export function createRequestGuard() {
  let generation = 0
  let disposed = false

  return {
    begin() {
      const requestGeneration = ++generation
      return {
        isCurrent() {
          return !disposed && requestGeneration === generation
        },
      }
    },
    invalidate() {
      generation += 1
    },
    dispose() {
      disposed = true
      generation += 1
    },
  }
}

export function useRequestGuard() {
  const guard = createRequestGuard()
  onUnmounted(guard.dispose)
  return guard
}
