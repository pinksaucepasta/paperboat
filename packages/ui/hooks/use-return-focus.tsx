import { useCallback, useLayoutEffect, useRef, useState } from "react"

/** Where the focus goes when a popup closes: to `opener`; `true` is Base UI's choice, `false` leaves it where it is. */
export function returnTarget(
  opener: Element | null,
  popup: Element | null,
  { activeElement: focused, body } = document,
): HTMLElement | boolean {
  // Something else took the focus while the dialog closed, such as the next dialog.
  if (focused && focused !== body && popup && !popup.contains(focused)) return false
  // `true` for an opener that is gone, such as a menu's item.
  return opener && opener !== body && opener.isConnected ? (opener as HTMLElement) : true
}

/** Rendered with the popup's content, so when the dialog opens and before anything in it can take the focus. */
function Opener({ keep }: { keep: (opener: Element | null) => void }) {
  const [opener] = useState(() => document.activeElement)
  useLayoutEffect(() => keep(opener), [keep, opener])
  return null
}

/**
 * Closing a dialog or sheet puts the focus back where it was. Base UI notes that place after React has already focused
 * an `autoFocus` field, so it would remember the field, which goes away with the dialog. `popup` goes on the content,
 * `mark` into it.
 */
export function useReturnFocus() {
  const ref = useRef<HTMLDivElement>(null)
  const opener = useRef<Element | null>(null)
  const keep = useCallback((element: Element | null) => {
    opener.current = element
  }, [])
  const finalFocus = useCallback(() => returnTarget(opener.current, ref.current), [])
  return { popup: { ref, finalFocus }, mark: <Opener keep={keep} /> }
}
