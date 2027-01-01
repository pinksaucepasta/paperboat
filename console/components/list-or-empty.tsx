"use client"

import { withCount } from "@/components/shell-scripts"
import { useLastCount } from "@/lib/last-count"
import { useHydrated } from "@/lib/use-hydrated"

/**
 * A list, or what the page shows when it has nothing (`empty`). Until `isEmpty` is known it is the one this page (or `name`)
 * was the last time. HTML made on the server can't know that: it has both, and the script after them keeps one before
 * anything is painted.
 */
export function ListOrEmpty({
  name = "{path}:empty",
  isEmpty,
  empty,
  children,
}: {
  name?: string
  /** Undefined while loading. */
  isEmpty: boolean | undefined
  empty: React.ReactNode
  children: React.ReactNode
}) {
  const last = useLastCount(name, isEmpty === undefined ? undefined : Number(isEmpty))
  const both = !useHydrated() && isEmpty === undefined
  const shown = isEmpty ?? last === 1
  return (
    <>
      {(both || shown) && (
        <div className="contents" hidden={both} suppressHydrationWarning>
          {empty}
        </div>
      )}
      {(both || !shown) && (
        <div className="contents" suppressHydrationWarning>
          {children}
        </div>
      )}
      {both && (
        <script
          // A function's source differs between the server's build and the browser's.
          suppressHydrationWarning
          dangerouslySetInnerHTML={{
            __html: withCount(
              name,
              `if(n==="1"){var l=s.previousElementSibling;l.hidden=true;l.previousElementSibling.hidden=false}`,
            ),
          }}
        />
      )}
    </>
  )
}
