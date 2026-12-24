import type { UnitState } from "./decide.ts"

// What counts as a problem, and what is mailed: pure functions, no I/O (lib/hub.ts reads and writes). This is what is watched from outside
// our server: the site, the regions, the probes, GitHub, the error tracker and the deploys. The server watches its own installation and its
// machines (server/internal/problems). `now` is mailed at once, `today` goes into one morning mail, `later` is only on the page.
export type Level = "now" | "today" | "later"
const MIN = 60_000, HOUR = 60 * MIN, DAY = 24 * HOUR

/** The one table of alerts. Every check behind them already waited before it says anything. */
export const RULES = {
  site_down: "now",
  region_down: "now",
  node_down: "today", // one of several in its region
  report_stopped: "today",
  tests_red: "today",
  error_often: "today",
  deploy: "today",
  probe_failed: "today",
  refused: "later", // anyone can cause one; a reporter of ours that is refused also goes silent, and that is mailed
  site_slow: "later",
  error_new: "later",
  error_back: "later",
  issue_new: "later",
} as const satisfies Record<string, Level>

/** How long a source may be quiet. The node list comes every minute, GitHub only when something happens there (its nightly run at least). */
export const SILENT = { nodes: 3 * MIN, device: 3 * MIN, errors: 20 * MIN, github: 30 * HOUR }
export const ERRORS_OFTEN = 10 // times within the last half to whole hour
const REFUSED_FOR = 15 * MIN // a refused reporter is a problem until this long after its last refused post
const ERROR_QUIET = DAY // an error nobody saw for this long is over

export interface Finding { key: string; source: string; title: string; detail: string; link?: string; level: Level; since?: number }
export interface Problem { seq: number; key: string; source: string; title: string; detail: string; link: string; level: Level; since: number; ended: number | null; mailed: number; muted: number }

export interface GitHubState { runs?: Record<string, { n: number; name: string; ok: boolean; url: string; at: number }>; issues?: Record<string, { title: string; url: string; at: number }> }
/** counts: [older, its time, newer, its time], so the rate is over the last half to whole hour. */
export interface ErrorIssue { title: string; url: string; first: number; last: number; counts: [number, number, number, number]; back?: number; opened?: number; often?: boolean }
export interface ErrorsState { issues?: Record<string, ErrorIssue>; resolved?: string[]; since?: number }
export interface DeployState { ts?: number; what?: string; result?: "kept" | "rolled_back" | "not_rolled_back" | "held"; reason?: string; at?: number }
export type ProbeState = Record<string, { text: string; at: number }>
export type RefusedState = Record<string, { why: string; at: number }>
export interface DrillState { until?: number; problems?: { title: string; detail: string; level: Level }[] }

export interface Unit { id: string; name: string; state: UnitState; since: number; component: string; component_name: string; role?: "edge" | "relay"; region?: string; region_name?: string; device?: string; line?: boolean }
export interface World {
  now: number
  units: Unit[]
  /** false when this deployment has no outside checks (the staging drill), so none can be missing */
  outside: boolean
  sources: Map<string, { seen: number; state: unknown }>
  /** the keys of the open problems: one that was down is over only when it is green again */
  open: Set<string>
}

/** Down, or it was and has not been green since: a unit that passes once, or that nothing can check for a moment, is not over yet. */
const down = (w: World, u: Unit, key: string) => u.state === "major" || (w.open.has(key) && u.state !== "operational")

function siteFindings(w: World): Finding[] {
  const out: Finding[] = [], comps = new Map<string, Unit[]>()
  for (const u of w.units) if (!u.role && !u.device) comps.set(u.component, [...(comps.get(u.component) ?? []), u])
  for (const [id, units] of comps) {
    const red = units.filter((u) => down(w, u, `site:${id}`)), slow = units.filter((u) => u.state === "degraded")
    const say = (list: Unit[]) => `Site check. ${list.map((u) => u.name).join(", ")}.`
    if (red.length) out.push({ key: `site:${id}`, source: "site", title: `${units[0].component_name} is down`, detail: say(red), since: Math.min(...red.map((u) => u.since)), level: RULES.site_down })
    else if (slow.length) out.push({ key: `slow:${id}`, source: "site", title: `${units[0].component_name} is slow or partly failing`, detail: say(slow), since: Math.min(...slow.map((u) => u.since)), level: RULES.site_slow })
  }
  const site = [...comps.values()].flat()
  if (w.outside && site.length && site.every((u) => u.state === "delayed")) out.push({ key: "silent:site", source: "site", title: "The outside checks stopped", detail: "Site check. It cannot reach the internet, or has not run.", since: Math.min(...site.map((u) => u.since)), level: RULES.report_stopped })
  return out
}

function nodeFindings(w: World): Finding[] {
  const out: Finding[] = [], regions = new Map<string, Unit[]>()
  for (const u of w.units) if (u.role && !u.device) regions.set(u.region!, [...(regions.get(u.region!) ?? []), u])
  const kinds = { edge: "Edges", relay: "Relays" }
  for (const [region, units] of regions) {
    const dead = (["edge", "relay"] as const).filter((role) => { const mine = units.filter((u) => u.role === role); return mine.length > 0 && mine.every((u) => down(w, u, `region:${region}`)) })
    if (dead.length) out.push({ key: `region:${region}`, source: "nodes", title: `${dead.length === 2 ? "Edges and relays" : kinds[dead[0]]} in ${units[0].region_name} are down`, detail: "Machine. No answer from outside.", since: Math.min(...units.filter((u) => dead.includes(u.role!)).map((u) => u.since)), level: RULES.region_down })
    for (const u of units) if (!dead.includes(u.role!) && u.state === "degraded" && !w.open.has(`node:${u.id}`)) out.push({ key: `slow:${u.id}`, source: "nodes", title: `${u.role === "edge" ? "Edge" : "Relay"} ${u.name} is slow`, detail: "Machine.", since: u.since, level: RULES.site_slow })
    for (const u of units) if (!dead.includes(u.role!) && down(w, u, `node:${u.id}`)) out.push({ key: `node:${u.id}`, source: "nodes", title: `${u.role === "edge" ? "Edge" : "Relay"} ${u.name} is not answering`, detail: "Machine. No answer from outside.", since: u.since, level: RULES.node_down })
  }
  return out
}

function deviceFindings(w: World): Finding[] {
  const out: Finding[] = []
  for (const u of w.units) if (u.device && !u.line && down(w, u, `probe:${u.id}`))
    out.push({ key: `probe:${u.id}`, source: `probe:${u.device}`, title: `${u.component_name}: ${u.name} fails`, detail: `Probe ${u.device}.`, since: u.since, level: RULES.probe_failed })
  for (const [id, { state }] of w.sources) if (id.startsWith("probe:"))
    for (const [step, line] of Object.entries(state as ProbeState)) out.push({ key: `${id}:${step}`, source: id, title: `Probe step ${step} fails`, detail: `Probe ${id.slice(6)}. ${line.text}`, since: line.at, level: RULES.probe_failed })
  return out
}

function gitHubFindings(s: GitHubState): Finding[] {
  const red = Object.entries(s.runs ?? {}).filter(([, r]) => !r.ok)
  return [
    ...(red.length ? [{ key: "tests", source: "github", title: "Tests fail on main", detail: `GitHub. ${red.map(([, r]) => r.name).join(", ")}.`, link: red[0][1].url, since: Math.min(...red.map(([, r]) => r.at)), level: RULES.tests_red }] : []),
    ...Object.entries(s.issues ?? {}).map(([n, i]) => ({ key: `issue:${n}`, source: "github", title: i.title, detail: `GitHub issue ${n}.`, link: i.url, since: i.at, level: RULES.issue_new })),
  ]
}

const errorRate = (i: ErrorIssue) => i.counts[2] - i.counts[0]
function errorFindings(w: World, s: ErrorsState): Finding[] {
  return Object.entries(s.issues ?? {}).flatMap(([id, i]): Finding[] => {
    if (i.opened === undefined || w.now - i.last > ERROR_QUIET) return []
    const level = i.often ? RULES.error_often : i.back ? RULES.error_back : RULES.error_new
    const detail = i.often ? `Errors. ${errorRate(i)} times in the last hour.` : i.back ? "Errors. It was solved and came back." : "Errors. New."
    return [{ key: `error:${id}`, source: "errors", title: i.title, detail, link: i.url, since: i.opened, level }]
  })
}

const DEPLOYS = {
  rolled_back: ["A deploy was rolled back", "The previous version serves again."],
  not_rolled_back: ["A failed deploy is still live", "It could not be rolled back. Deploy a fix, or finish the rollback by hand."],
  held: ["A deploy needs a look", "What was switched could not be checked. Nothing was rolled back."],
} as const

/** Everything wrong right now, worst first. */
export function findings(w: World): Finding[] {
  const at = <T>(id: string) => (w.sources.get(id)?.state ?? {}) as T
  const out = [...siteFindings(w), ...nodeFindings(w)]
  const nodes = w.sources.get("nodes")
  if (nodes && w.now - nodes.seen > SILENT.nodes && !out.some((f) => f.key === "site:api"))
    out.push({ key: "silent:nodes", source: "nodes", title: "The server stopped sending its node list", detail: "Server. The site still answers. Nodes added or removed since are not checked.", since: nodes.seen, level: RULES.report_stopped })
  out.push(...deviceFindings(w))
  const seen = (id: string, name: string, what: string, limit: number) => { const s = w.sources.get(id); if (s && w.now - s.seen > limit) out.push({ key: `silent:${id}`, source: id, title: `${name} stopped reporting`, detail: what, since: s.seen, level: RULES.report_stopped }) }
  for (const id of w.sources.keys()) if (id.startsWith("device:")) seen(id, `Probe ${id.slice(7)}`, "Probe.", SILENT.device)
  out.push(...gitHubFindings(at("github")), ...errorFindings(w, at("errors")))
  seen("github", "GitHub", "GitHub. No news from it, not even the nightly tests.", SILENT.github)
  seen("errors", "Error tracking", "Errors. It does not answer.", SILENT.errors)
  const deploy = at<DeployState>("deploy")
  if (deploy.result && deploy.result !== "kept") out.push({ key: "deploy", source: "deploy", title: DEPLOYS[deploy.result][0], detail: `Release. ${deploy.what ?? ""}. ${DEPLOYS[deploy.result][1]}${deploy.reason ? ` Cause: ${deploy.reason}` : ""}`, since: deploy.at, level: RULES.deploy })
  for (const [name, r] of Object.entries(at<RefusedState>("refused"))) if (w.now - r.at <= REFUSED_FOR) out.push({ key: `refused:${name}`, source: "refused", title: `Reports from ${name} are refused`, detail: `Reports. ${r.why}.`, level: RULES.refused })
  const drill = at<DrillState>("drill")
  if ((drill.until ?? 0) > w.now) for (const [i, p] of (drill.problems ?? []).entries()) out.push({ key: `drill:${i}`, source: "drill", title: p.title, detail: p.detail, level: p.level })
  return out
}
/** An error tracker that does not answer says nothing about its errors: they stay open, unchanged, until it does. */
export function held(p: Pick<Problem, "key" | "source">, w: World): boolean {
  const s = w.sources.get(p.source)
  return p.source === "errors" && !p.key.startsWith("silent:") && s !== undefined && w.now - s.seen > SILENT.errors
}

export interface Step { insert: (Finding & { since: number })[]; update: (Pick<Problem, "seq" | "source" | "title" | "detail" | "link" | "level" | "mailed"> & { key: string })[]; end: Problem[] }

/** What changes in the problem list. */
export function advance(open: Problem[], found: Finding[], w: World): Step {
  const step: Step = { insert: [], update: [], end: [] }
  const byKey = new Map(open.map((p) => [p.key, p]))
  for (const f of found) {
    const p = byKey.get(f.key)
    byKey.delete(f.key)
    if (!p) { step.insert.push({ ...f, since: Math.min(f.since ?? w.now, w.now) }); continue }
    if (p.title !== f.title || p.detail !== f.detail || p.link !== (f.link ?? "") || p.level !== f.level)
      step.update.push({ seq: p.seq, key: p.key, source: p.source, title: f.title, detail: f.detail, link: f.link ?? "", level: f.level, mailed: p.mailed })
  }
  for (const p of byKey.values()) if (!held(p, w)) step.end.push(p)
  return step
}

export const MAILED = { no: 0, morning: 1, now: 2 }
export const MAIL_GAP = 10 * MIN // between two mails about things that are wrong now
export const SETTLE = MIN, GROUP_WAIT = 3 * MIN // things that start together make one mail: wait until nothing new has started for a minute, at most three
export const MORNING_UTC = 2.5 * HOUR // 08:00 in India

/** The problems to mail now, or [] when there are none or it is not time yet. */
export function dueNow(open: Problem[], lastMail: number, now: number): Problem[] {
  const urgent = open.filter((p) => p.level === "now" && p.mailed < MAILED.now && !p.muted)
  if (urgent.length === 0 || now - lastMail < MAIL_GAP) return []
  const starts = urgent.map((p) => p.since)
  return now - Math.max(...starts) >= SETTLE || now - Math.min(...starts) >= GROUP_WAIT ? urgent : []
}

/** The morning mail's problems: what is new since the last one, with whatever urgent thing is still open; [] when nothing new is open. */
export function dueMorning(open: Problem[]): Problem[] {
  const list = open.filter((p) => !p.muted && p.level !== "later")
  return list.some((p) => p.level === "today" && p.mailed === MAILED.no) ? list : []
}
export const morningOf = (now: number) => new Date(now - MORNING_UTC).toISOString().slice(0, 10)
