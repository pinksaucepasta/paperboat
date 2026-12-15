// The status state machine: pure functions, no I/O. One vantage point decides each unit (the public page: the Worker's own checks;
// the admin view: the probe device), and the rules are user rules (see README.md):
//  1. red only after FAIL_RUN failed checks in a row
//  3. green returns after PASS_RUN passes in a row
//  4. degraded on latency or a partial failure
//  5. data older than 3 minutes is "delayed", never green
// A vantage that loses its own internet sends no results (rule 2), so its series simply goes stale.

export type State = "operational" | "degraded" | "major" | "delayed"
/** "new": a unit the page has not decided yet (a node just enrolled): collecting data, shown on its own row, never "delayed" (store.ts NEW_MS). */
export type UnitState = State | "new"

export const FRESH_MS = 180_000 // a vantage point with no result newer than this does not count (rule 5)
export const WINDOW_MS = 600_000 // results older than this are not "in a row" any more
export const FAIL_RUN = 3
export const PASS_RUN = 5

export interface Sample {
  ts: number
  ok: boolean
  ms: number
}
export interface Series {
  vantage: string
  samples: Sample[] // oldest first
}
export type VantageView = "fail" | "slow" | "pass" | "mixed" | "stale"
export interface Evidence {
  vantage: string
  view: VantageView
  last?: Sample
}
export interface UnitDecision {
  state: State
  evidence: Evidence[]
}

const slow = (s: Sample, slowMs: number) => !s.ok || s.ms > slowMs
const tail = (series: Series, now: number, n: number): Sample[] | null => {
  const recent = series.samples.filter((s) => s.ts >= now - WINDOW_MS)
  return recent.length >= n ? recent.slice(-n) : null
}

export function view(series: Series, now: number, slowMs: number): Evidence {
  const last = series.samples[series.samples.length - 1]
  if (!last || last.ts < now - FRESH_MS) return { vantage: series.vantage, view: "stale", last }
  const fail = tail(series, now, FAIL_RUN)
  const five = tail(series, now, PASS_RUN)
  let v: VantageView = "mixed"
  if (fail && fail.every((s) => !s.ok)) v = "fail"
  else if (fail && fail.every((s) => slow(s, slowMs))) v = "slow"
  else if (five && five.every((s) => !slow(s, slowMs))) v = "pass"
  return { vantage: series.vantage, view: v, last }
}

/** One unit from its one vantage point. */
export function decideUnit(prev: State, now: number, series: Series, slowMs: number): UnitDecision {
  const e = view(series, now, slowMs)
  const evidence = [e]
  if (e.view === "stale") return { state: "delayed", evidence }
  if (e.view === "fail") return { state: "major", evidence }
  if (e.view === "slow") return { state: "degraded", evidence }
  // A healthy unit stays healthy. A bad or delayed one needs the pass run before it is green (rule 3); until then a delayed
  // unit stays delayed (not enough data to say anything) and a bad one is no longer confirmed red but not yet green.
  if (prev === "operational" || e.view === "pass") return { state: "operational", evidence }
  return { state: prev === "delayed" ? "delayed" : "degraded", evidence }
}

/** A component from its units (regions or checks): all down is major, some down or slow is degraded. */
export function decideComponent(units: State[]): State {
  if (units.length === 0) return "delayed"
  if (units.every((u) => u === "major")) return "major"
  if (units.some((u) => u === "major" || u === "degraded")) return "degraded"
  if (units.some((u) => u === "delayed")) return "delayed"
  return "operational"
}
