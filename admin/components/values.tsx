"use client"

import { useState } from "react"
import { CheckIcon, CopyIcon } from "@phosphor-icons/react"
import { cn } from "@/lib/utils"

const good = new Set(["done", "signing", "actioned", "active", "online", "ready", "succeeded", "enabled", "connected", "resolved", "live", "success", "healthy"])
const bad = new Set(["banned", "suspended", "failed", "dead_letter", "past_due", "unpaid", "revoked", "stale", "disabled", "offline", "unhealthy", "blocked", "legal_block", "expired", "not_ready"])
const waiting = new Set(["pending", "uncertain", "draining", "waiting", "scheduled", "degraded", "open", "unresolved", "incomplete", "rolled back", "rolled_back"])

/** A state as the console shows one: a dot and the word. Green works, red is broken, amber needs a look. */
export function StatusBadge({ state }: { state: string }) {
  const color = good.has(state) ? "bg-success" : bad.has(state) ? "bg-destructive" : waiting.has(state) ? "bg-amber-500" : "bg-muted-foreground/35"
  return (
    <span className="inline-flex items-center gap-1.5 whitespace-nowrap" data-state-word={state}>
      <span className={cn("dot-beside-text size-1.5 shrink-0 rounded-full", color)} aria-hidden />
      <span className="inline-block first-letter:uppercase">{state.replaceAll("_", " ")}</span>
    </span>
  )
}

export function Mono({ children }: { children: React.ReactNode }) {
  return <span className="font-mono text-xs">{children}</span>
}

/** An id or address that copies when clicked; the icon shows the result (the console's CopyRow). */
export function Copyable({ value }: { value: string }) {
  const [copied, setCopied] = useState(false)
  return (
    <button
      type="button"
      className="group inline-flex max-w-full items-center gap-1.5 rounded-sm text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
      aria-label={copied ? "Copied" : `Copy ${value}`}
      onClick={() =>
        navigator.clipboard?.writeText(value).then(
          () => {
            setCopied(true)
            setTimeout(() => setCopied(false), 1500)
          },
          () => {},
        )
      }
    >
      <span className="truncate font-mono text-xs">{value}</span>
      {copied ? <CheckIcon className="size-3.5 shrink-0 text-success" /> : <CopyIcon className="size-3.5 shrink-0 text-muted-foreground opacity-0 group-hover:opacity-100 group-focus-visible:opacity-100" />}
    </button>
  )
}
