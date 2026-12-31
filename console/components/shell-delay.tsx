"use client"

import { useQueryClient } from "@tanstack/react-query"
import { useEffect, useState } from "react"
import { useHydrated } from "@/lib/use-hydrated"

/**
 * Holds a page's shell back for a moment (globals.css .shell-delay), so a fast answer replaces it unseen. A page the
 * browser already knows (every read on screen has data) has nothing to wait for and shows at once. The shell that comes
 * as HTML can't know how the page looked last time: it shows only when the server itself is slow to send the page.
 */
export function ShellDelay({ children }: { children: React.ReactNode }) {
  const client = useQueryClient()
  const html = !useHydrated()
  const [known, setKnown] = useState(false)
  useEffect(() => {
    const active = client.getQueryCache().findAll({ type: "active" })
    // eslint-disable-next-line react-hooks/set-state-in-effect -- the reads on screen are known once they are mounted
    if (active.every((query) => query.state.status !== "pending")) setKnown(true)
  }, [client])
  return (
    <div
      className="shell-delay flex min-h-0 flex-1 flex-col"
      data-known={known || undefined}
      data-html={html || undefined}
    >
      {children}
    </div>
  )
}
