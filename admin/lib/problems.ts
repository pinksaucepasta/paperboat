"use client"

import { useApiQuery, useCanOperate } from "@/lib/api"

/** One thing wrong with Paperboat's own production, as the status Worker decides it (status/lib/problems.ts holds the rules). Times are epoch milliseconds. */
export type Problem = { seq: number; title: string; detail: string; link: string; level: "now" | "today" | "later"; since: number; ended: number | null; muted: number }
export type Watched = { id: string; title: string; note: string; open: number; rows: { name: string; seen: number | null; note: string; ok: boolean }[] }
export type Problems = { configured: true; now: number; at: number; open: Problem[]; fixed: Problem[]; watched: Watched[] } | { configured: false }

/** Asked once a minute, as often as the Worker decides; only by the roles that may see it. */
export function useProblems() {
  return useApiQuery<Problems>(["problems"], useCanOperate() ? "/status/problems" : null, 60_000)
}

/** The Worker decides every minute; when its last look is older than this, what it shows is old news. */
export const PROBLEMS_STALE = 5 * 60_000
