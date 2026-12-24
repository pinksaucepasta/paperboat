"use client"

import { useState } from "react"
import { cn } from "@/lib/utils"

/** A long text or list in a row: one line until it is clicked. */
export function OneLine({ children, className }: { children: React.ReactNode; className?: string }) {
  const [open, setOpen] = useState(false)
  return (
    <button
      type="button"
      aria-expanded={open}
      onClick={() => setOpen(!open)}
      className={cn("block max-w-full min-w-0 text-left", open ? "wrap-anywhere" : "truncate", className)}
    >
      {children}
    </button>
  )
}
