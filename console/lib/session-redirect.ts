/**
 * Holds the "session ended" sign-in redirect while a full-page navigation is already under way, so a background 401
 * cannot cancel it and replace its `return_to` with the page being left. If the navigation never leaves, the redirect
 * goes out after the grace.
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
