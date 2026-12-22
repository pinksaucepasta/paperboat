import type { Query, QueryClient } from "@tanstack/react-query"

/** A machine as presence sees it: lib/api.ts Machine without a circular import. */
type Seen = { id: string; online: boolean; update?: { state: string } | null }

type Answered = { state: { data?: unknown } }

const second = 1_000
const often = 3 * second
const seldom = 10 * second
/** How long presence is read often after something that makes it matter. */
const attention = 30 * second

/** The states of an update under way. */
export const updating = new Set(["checking", "downloading", "staged", "activating"])

let oftenUntil = 0
let waits = 0
let client: QueryClient | undefined

const polled = (query: Query) =>
  query.observers.filter(({ options }) => options.refetchOnWindowFocus === "always" && options.enabled !== false)

/** Presence matters now: a page opened, the tab is back, a machine was changed, or an answer differs from the last. */
export function presenceMatters() {
  oftenUntil = Date.now() + attention
  // Timers already running were set for the slower rate: setting the same options works them out again.
  for (const query of client?.getQueryCache().findAll({ queryKey: ["machines"], type: "active" }) ?? [])
    for (const observer of polled(query)) observer.setOptions(observer.options)
}

/** Follows the tab: shown again or focused, presence matters. Returns the cleanup. */
export function watchPresence(queryClient: QueryClient): () => void {
  client = queryClient
  const back = () => document.visibilityState === "visible" && presenceMatters()
  window.addEventListener("focus", back)
  document.addEventListener("visibilitychange", back)
  return () => {
    client = undefined
    window.removeEventListener("focus", back)
    document.removeEventListener("visibilitychange", back)
  }
}

/** Something on screen waits for a machine (a join): read often until the returned function is called. */
export function awaitPresence(): () => void {
  waits++
  presenceMatters()
  return () => {
    waits--
    presenceMatters()
  }
}

function machinesIn(data: unknown): Seen[] {
  if (!data) return []
  const items = (data as { items?: Seen[] }).items
  return items ?? [data as Seen]
}

const states = (data: unknown) => JSON.stringify(machinesIn(data).map(({ id, online, update }) => [id, online, update?.state]))

/**
 * How long until machine presence is read again: 3 s while it matters (30 s after `presenceMatters`, or while a join or
 * update is under way), otherwise 10 s. A hidden tab reads nothing (react-query's default), and reads once when shown
 * again (`presence.refetchOnWindowFocus`).
 */
export function presenceInterval(query: Answered): number {
  if (typeof window === "undefined") return seldom // no polling, and no clock, in a prerender
  const watched = machinesIn(query.state.data).some((machine) => updating.has(machine.update?.state ?? ""))
  return waits > 0 || watched || Date.now() < oftenUntil ? often : seldom
}

/** What every query that shows live presence is read with. */
export const presence = { refetchInterval: presenceInterval, refetchOnWindowFocus: "always" as const }

const isList = (query: Query) => Boolean((query.state.data as { items?: unknown } | undefined)?.items)

/** One machine's own read stands back while a list on screen, polled for presence, already brings it (`presenceRead`). */
export const machinePresence = (id: string) => (query: Answered) => {
  const listed = client
    ?.getQueryCache()
    .findAll({ queryKey: ["machines"], type: "active" })
    .some(
      (other) =>
        isList(other) &&
        polled(other).length > 0 &&
        machinesIn(other.state.data).some((machine) => machine.id === id),
    )
  return listed ? 2 * seldom : presenceInterval(query)
}

/**
 * Takes a presence answer in: a changed one is followed closely and re-reads the counts made from it, and a list's
 * machines go to the pages that show one of them, so no part of the tab asks again for what another part just read.
 */
export function presenceRead<T>(queryClient: QueryClient, queryKey: readonly unknown[], answer: T): T {
  const before = queryClient.getQueryData(queryKey)
  if (before && states(before) !== states(answer)) {
    presenceMatters()
    void queryClient.invalidateQueries({ predicate: ({ queryKey: key }) => key[0] === "machines" && key[2] === "summary" })
  }
  if ((answer as { items?: unknown }).items)
    for (const machine of machinesIn(answer))
      queryClient.setQueryData<Seen>(["machines", "one", machine.id], (old) => old && { ...old, ...machine })
  return answer
}
