"use client"

import { createContext, Suspense, useContext, useEffect } from "react"
import { useHydrated } from "@/lib/use-hydrated"

/** Called each time a part of the page has become the browser's own; whoever hides the page until all have, listens (ServerData). */
export const PartDrawn = createContext<() => void>(() => {})

/**
 * A part of a page that reads its address, behind the `<Suspense>` that needs. React makes the server's HTML of it the
 * browser's own later than the page around it, and until then it can't have the size it had the last time: `undrawn`
 * tells that in the HTML.
 */
export function Part({ fallback, children }: { fallback?: React.ReactNode; children: React.ReactNode }) {
  return (
    <Suspense
      fallback={
        <>
          <Undrawn />
          {fallback}
        </>
      }
    >
      <Undrawn />
      {children}
    </Suspense>
  )
}

/** In the HTML until the browser has the part it is in: every `Part`, and what each page has (PageHeader), as Next puts a page behind such a boundary too. */
export function Undrawn() {
  const drawn = useContext(PartDrawn)
  const hydrated = useHydrated()
  useEffect(() => drawn(), [drawn, hydrated])
  return hydrated ? null : <span hidden data-undrawn />
}

/** Whether parts of `page` are still the server's HTML, those of a page inside it and of a shell that waits unseen aside. */
export const partsLeft = (page: Element) =>
  [...page.querySelectorAll("[data-undrawn]")].some(
    (part) => part.closest("[data-page-parts]") === page && !part.closest(".shell-delay"),
  )
