/**
 * The footer's status line: what the status page's public API (/api/v2/summary.json) says, in a few words.
 * Never green without fresh data: an answer we can't read, or one older than the status page itself accepts, is "unknown".
 */
export type StatusLine = { tone: "ok" | "warn" | "down" | "unknown"; text: string }

/** The same limit as the status page (STALE_MS in status/src/scripts/model.ts). */
export const STALE_MS = 180_000

const lines: Record<string, StatusLine> = {
  none: { tone: "ok", text: "All systems afloat" },
  maintenance: { tone: "warn", text: "Maintenance in progress" },
  minor: { tone: "warn", text: "Some systems have trouble" },
  major: { tone: "down", text: "Some systems are down" },
  critical: { tone: "down", text: "Major outage" },
}

export function statusLine(body: unknown, now: number): StatusLine {
  const { page, status } = (body ?? {}) as { page?: { updated_at?: string }; status?: { indicator?: string } }
  const age = Math.abs(now - Date.parse(page?.updated_at ?? ""))
  if (Number.isNaN(age)) return { tone: "unknown", text: "Status unknown" }
  if (age > STALE_MS) return { tone: "unknown", text: "Status data delayed" }
  return (
    (Object.hasOwn(lines, status?.indicator ?? "") && lines[status!.indicator!]) || {
      tone: "unknown",
      text: "Status unknown",
    }
  )
}
