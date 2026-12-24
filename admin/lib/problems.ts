"use client"

import { useApiQuery, useCan, useFeature } from "@/lib/api"

/** One thing wrong with Paperboat's own service as seen from outside, as the status Worker decides it (status/lib/problems.ts holds the rules). Times are epoch milliseconds. */
export type Problem = { seq: number; title: string; detail: string; link: string; level: "now" | "today" | "later"; since: number; ended: number | null; muted: number }
export type Watched = { id: string; title: string; note: string; open: number; rows: { name: string; seen: number | null; note: string; ok: boolean }[] }
export type Problems = { configured: true; now: number; at: number; open: Problem[]; fixed: Problem[]; watched: Watched[] } | { configured: false }

/** Asked once a minute, as often as the Worker decides; only by the roles that may see it, where a status service watches the server. */
export function useProblems() {
  const watched = useFeature("status_page")
  return useApiQuery<Problems>(["problems"], useCan("operate") && watched ? "/status/problems" : null, 60_000)
}

/** The Worker decides every minute; when its last look is older than this, what it shows is old news. */
export const PROBLEMS_STALE = 5 * 60_000

/** "4 min", "2 h", "3 days": how long something lasted. */
export function lasted(ms: number): string {
  const minutes = Math.max(1, Math.round(ms / 60_000))
  if (minutes < 60) return `${minutes} min`
  const hours = Math.round(minutes / 60)
  return hours < 48 ? `${hours} h` : `${Math.round(hours / 24)} days`
}
