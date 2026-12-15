// The status state machine: pure functions, no I/O. Every rule here is a user rule (see README.md):
//  1. red only when >=2 independent vantage points fail 3 checks in a row; a unit only ONE vantage point is declared for (the single probe
//     device, no Worker check beside it) is red after PASS_RUN failed checks in a row: the same length its recovery needs
//  3. green returns after 5 passes in a row
//  4. degraded on latency or a partial failure
//  5. data older than 3 minutes is "delayed", never green
// Probe hosts that lose their own internet send no results (rule 2), so their series simply goes stale.

export type State = "operational" | "degraded" | "major" | "delayed"
/** "new": a unit the page has not decided yet (a node just enrolled): collecting data, shown on its own row, never "delayed" (store.ts NEW_MS). */
export type UnitState = State | "new"

export const FRESH_MS = 180_000 // a vantage point with no result newer than this does not count (rule 5)
export const WINDOW_MS = 600_000 // results older than this are not "in a row" any more
export const FAIL_RUN = 3
export const PASS_RUN = 5
export const CONFIRM = 2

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

export function view(series: Series, now: number, slowMs: number, failRun = FAIL_RUN): Evidence {
  const last = series.samples[series.samples.length - 1]
  if (!last || last.ts < now - FRESH_MS) return { vantage: series.vantage, view: "stale", last }
  const run = tail(series, now, failRun) // on a solo unit, 3 or 4 failures in a row are "slow" below: degraded, not confirmed red
  const three = tail(series, now, FAIL_RUN)
  const five = tail(series, now, PASS_RUN)
  let v: VantageView = "mixed"
  if (run && run.every((s) => !s.ok)) v = "fail"
  else if (three && three.every((s) => slow(s, slowMs))) v = "slow"
  else if (five && five.every((s) => !slow(s, slowMs))) v = "pass"
  return { vantage: series.vantage, view: v, last }
}

/**
 * One unit (a check, or a check on one node) from every vantage point declared for it. A unit with a single declared vantage point has
 * no second witness to wait for, so that one decides (`confirm` 1) but only after PASS_RUN failed checks in a row. A unit with two
 * declared vantage points whose second is silent is never solo: it stays "degraded" below.
 */
export function decideUnit(prev: State, now: number, series: Series[], slowMs: number): UnitDecision {
  const solo = series.length < CONFIRM
  const confirm = solo ? 1 : CONFIRM
  const evidence = series.map((s) => view(s, now, slowMs, solo ? PASS_RUN : FAIL_RUN))
  const fresh = evidence.filter((e) => e.view !== "stale")
  if (fresh.length === 0) return { state: "delayed", evidence }
  const count = (v: VantageView) => fresh.filter((e) => e.view === v).length
  const failing = count("fail")
  const bad = failing + count("slow")
  if (failing >= confirm) return { state: "major", evidence }
  if (bad >= confirm) return { state: "degraded", evidence }
  // One witness alone cannot make a unit red, but it must not leave it green either: with the corroborating vantage point
  // silent, a failing or slow witness is "degraded".
  if (fresh.length < confirm && bad >= 1) return { state: "degraded", evidence }
  const recovered = count("pass") >= Math.min(confirm, fresh.length)
  // A healthy unit stays healthy. A bad or delayed one needs the pass run before it is green (rule 3); until then a delayed
  // unit stays delayed (not enough data to say anything) and a bad one is no longer confirmed red but not yet green.
  if (prev === "operational" || recovered) return { state: "operational", evidence }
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
