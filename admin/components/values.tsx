import { StatusDot } from "@/components/status-dot"

const good = new Set(["done", "signing", "actioned", "active", "online", "ready", "succeeded", "enabled", "connected", "resolved", "live", "success", "healthy"])
const bad = new Set(["banned", "suspended", "failed", "dead_letter", "past_due", "unpaid", "revoked", "stale", "disabled", "offline", "unhealthy", "blocked", "legal_block", "expired", "not_ready"])
const waiting = new Set(["pending", "uncertain", "draining", "waiting", "scheduled", "degraded", "open", "unresolved", "incomplete", "rolled back", "rolled_back"])

/** A state as the console shows one: a dot and the word. Green works, red is broken, amber needs a look. */
export function StatusBadge({ state }: { state: string }) {
  return (
    <span className="inline-flex h-[1lh] items-center gap-2 whitespace-nowrap" data-state-word={state}>
      <StatusDot online={good.has(state)} warn={waiting.has(state)} className={bad.has(state) ? "bg-destructive" : undefined} />
      <span className="inline-block trim-cap first-letter:uppercase">{state.replaceAll("_", " ")}</span>
    </span>
  )
}

export function Mono({ children }: { children: React.ReactNode }) {
  return <span className="font-mono text-code">{children}</span>
}
