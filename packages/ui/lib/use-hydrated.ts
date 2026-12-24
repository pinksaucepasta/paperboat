import { useSyncExternalStore } from "react"

const subscribeNothing = () => () => {}

/** False in the server's HTML and while React hydrates it; true once the page's event handlers are attached. */
export function useHydrated(): boolean {
  return useSyncExternalStore(
    subscribeNothing,
    () => true,
    () => false,
  )
}
