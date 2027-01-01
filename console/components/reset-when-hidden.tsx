"use client"

import { Fragment, useLayoutEffect, useRef, useState } from "react"

/**
 * Leaving a page ends its flows. Next keeps visited pages mounted but hidden (cacheComponents), so open dialogs and
 * drafts would come back; hiding runs this layout-effect cleanup, which remounts the subtree. Flows that must survive a
 * reload live in the URL. Used by each route's template.tsx.
 */
export function ResetWhenHidden({ children }: { children: React.ReactNode }) {
  const [visit, setVisit] = useState(0)
  const shown = useRef(false)
  useLayoutEffect(() => {
    shown.current = true
    return () => {
      shown.current = false
      // Development runs every new effect twice: only a page that stays hidden is reset, or a window carried over
      // from the shell would close as the page arrives.
      queueMicrotask(() => {
        if (!shown.current) setVisit((n) => n + 1)
      })
    }
  }, [])
  return <Fragment key={visit}>{children}</Fragment>
}
