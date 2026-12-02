/**
 * Holds the "session ended" sign-in redirect while a full-page navigation is already under way.
 *
 * After the session ends, Next sends a click to another page as a full navigation, and the proxy
 * answers it with sign-in and that page as `return_to`. A background read failing with 401 at the
 * same moment used to send its own redirect with the page being left as `return_to`, cancelling the
 * navigation: the visitor signed in and landed back on the old page (G-02). The navigation that is
 * already leaving keeps the visitor's target; if it never leaves (stopped, a download), the
 * redirect still goes out once the grace ends.
 */
export const leaveGraceMs = 5_000

let leavingSince = 0

export function noteLeaving(now: number): void {
  leavingSince = now
}

/** How long the sign-in redirect still waits for a navigation in flight; 0 sends it now. */
export function signInDelay(now: number): number {
  if (!leavingSince) return 0
  const left = leavingSince + leaveGraceMs - now
  return left > 0 ? left : 0
}

type NavigateEvent = Event & { destination?: { sameDocument?: boolean }; downloadRequest?: string | null }
type Watchable = { addEventListener?: (type: string, listener: (event: Event) => void) => void }

/**
 * Notes when the page starts leaving: the Navigation API's navigate event for cross-document
 * navigations where present (it doesn't affect the back/forward cache), otherwise beforeunload.
 */
export function watchLeaving(win: Watchable & { navigation?: Watchable }): void {
  const navigation = win.navigation
  if (typeof navigation?.addEventListener === "function") {
    navigation.addEventListener("navigate", (event) => {
      const navigate = event as NavigateEvent
      if (navigate.destination?.sameDocument || navigate.downloadRequest) return
      noteLeaving(Date.now())
    })
    return
  }
  if (typeof win.addEventListener === "function") win.addEventListener("beforeunload", () => noteLeaving(Date.now()))
}

/** Waits until no navigation in flight still holds the redirect. */
export async function untilNotLeaving(sleep = (ms: number) => new Promise<void>((resolve) => setTimeout(resolve, ms))) {
  for (let wait = signInDelay(Date.now()); wait > 0; wait = signInDelay(Date.now())) await sleep(wait)
}
