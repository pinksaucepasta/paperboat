import { useEffect } from "react"

const key = "pb-reloaded-for-a-part"

/**
 * A loader for next/dynamic. A part whose file is gone (a new release while the page is open) reloads the page, which
 * brings the new files; if one fails again right after that, the error page says so instead of reloading in a loop.
 * Offline nothing is reloaded: the browser would replace the page with its own. `keep` puts away what the reload would
 * lose; when it fails, the page stays.
 */
export const orReload =
  <T>(load: () => Promise<T>, keep?: () => void) =>
  () =>
    load().catch((error: unknown): Promise<T> => {
      if (typeof window === "undefined" || navigator.onLine === false || !mayReload()) throw error
      keep?.()
      window.location.reload()
      // Nothing shows until the page is replaced.
      return new Promise(() => {})
    })

function mayReload() {
  try {
    if (Date.now() - Number(sessionStorage.getItem(key)) < 30_000) return false
    sessionStorage.setItem(key, String(Date.now()))
    return true
  } catch {
    // Without storage a loop could not be noticed.
    return false
  }
}

/** Fetches a part before it is opened. A failure is quiet here: opening the part answers it. */
export const loadAhead = (load: () => Promise<unknown>) => void load().catch(() => {})

/** Fetches a part once the page has nothing else to do, so its first opening does not wait. */
export function useLoadWhenIdle(load: () => Promise<unknown>) {
  useEffect(() => {
    const run = () => loadAhead(load)
    // Safari has no requestIdleCallback.
    if (typeof window.requestIdleCallback === "function") window.requestIdleCallback(run)
    else setTimeout(run, 1000)
  }, [load])
}
