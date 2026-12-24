import { useSyncExternalStore } from "react"

const query = "(max-width: 767px)"

function subscribe(onChange: () => void) {
  const media = window.matchMedia(query)
  media.addEventListener("change", onChange)
  return () => media.removeEventListener("change", onChange)
}

/** For event handlers; a component uses `useIsMobile`. */
export const isMobileNow = () => window.matchMedia(query).matches

export function useIsMobile() {
  return useSyncExternalStore(
    subscribe,
    isMobileNow,
    () => false,
  )
}
