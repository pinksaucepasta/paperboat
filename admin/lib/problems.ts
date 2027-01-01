"use client"

import { useApiQuery, useCan, useFeature, type Data } from "@/lib/api"

/** One thing wrong with Paperboat's own service as seen from outside, as the status Worker decides it (status/lib/problems.ts holds the rules). Times are epoch milliseconds. */
export type Problem = {
  seq: number
  /** The same when it comes back. */
  key: string
  title: string
  detail: string
  link: string
  level: "now" | "today" | "later"
  since: number
  ended: number | null
  muted: number
}
export type Watched = {
  id: string
  title: string
  note: string
  open: number
  rows: { name: string; seen: number | null; note: string; ok: boolean }[]
}
export type Problems =
  | { configured: true; now: number; at: number; open: Problem[]; fixed: Problem[]; watched: Watched[] }
  | { configured: false }

/** Asked once a minute, as often as the Worker decides; only by the roles that may see it, where a status service watches the server. */
export function useProblems() {
  const watched = useFeature("status_page")
  return useApiQuery<Problems>(["problems"], useCan("operate") && watched ? "/status/problems" : null, 60_000)
}

export type OpenProblem = {
  key: string
  title: string
  detail: string
  link?: string
  level: Problem["level"]
  since: number
}

/** What is open now, newest first: from the status service where one watches the server, else the server's own list. */
export function useOpenProblems() {
  const watched = useFeature("status_page")
  const operate = useCan("operate")
  const status = useProblems()
  // A panel with no status service set up shows the server's own list.
  const external = watched && status.data?.configured !== false
  const own = useApiQuery<Data<"/v1/admin/problems">>(
    ["installation-problems"],
    operate && !external ? "/v1/admin/problems" : null,
    30_000,
  )
  const open: OpenProblem[] | undefined = external
    ? status.data?.configured
      ? status.data.open.map((p) => ({
          key: p.key,
          title: p.title,
          detail: p.detail,
          level: p.level,
          since: p.since,
        }))
      : undefined
    : own.data?.open.map((p) => ({
        key: p.key,
        title: p.title,
        detail: p.detail,
        link: p.link,
        level: p.level,
        since: Date.parse(p.since),
      }))
  return { open: open?.toSorted((a, b) => b.since - a.since), query: external ? status : own }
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
