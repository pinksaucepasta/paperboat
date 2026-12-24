import type { UnitState } from "./decide.ts"

// What counts as a problem, and what is mailed: pure functions, no I/O (lib/hub.ts reads and writes). `now` is mailed once it has
// lasted, `today` goes into one morning mail, `later` is only on the page. A Paperboat server applies the same rules to its own
// machines (server/internal/problems); shared/testdata/problem-rules.json, read by both test suites, keeps the two equal.
export type Level = "now" | "today" | "later"
const MIN = 60_000, HOUR = 60 * MIN, DAY = 24 * HOUR

/** The one table of alerts. `after`: how long it must last first (0: the check behind it already waited three minutes). */
export const RULES = {
  site_down: { level: "now", after: 0 },
  region_down: { level: "now", after: 0 },
  machine_down: { level: "now", after: 0 }, // our server, database or console host: no report and no answer from outside
  database_disk_full: { level: "now", after: 3 * MIN },
  backup: { level: "now", after: 3 * MIN },
  node_down: { level: "today", after: 0 }, // one of several in its region
  report_stopped: { level: "today", after: 0 },
  disk_high: { level: "today", after: 3 * MIN },
  files_high: { level: "today", after: 3 * MIN },
  ports_full: { level: "now", after: 0 },
  ports_high: { level: "today", after: 0 },
  tests_red: { level: "today", after: 0 },
  error_often: { level: "today", after: 0 },
  deploy: { level: "today", after: 0 },
  probe_failed: { level: "today", after: 0 },
  refused: { level: "later", after: 0 }, // anyone can cause one; a reporter of ours that is refused also goes silent, and that is mailed
  site_slow: { level: "later", after: 0 },
  memory_high: { level: "later", after: 10 * MIN },
  cpu_high: { level: "later", after: 10 * MIN },
  error_new: { level: "later", after: 0 },
  error_back: { level: "later", after: 0 },
  issue_new: { level: "later", after: 0 },
  queue: { level: "later", after: 10 * MIN },
} as const satisfies Record<string, { level: Level; after: number }>

/** Percent full, and the points it must fall below its line before the problem is over. */
export const LINES = { disk: 80, database_disk: 90, files: 80, memory: 90, cpu: 90, ports: 70, ports_full: 90 }
export const MARGIN = 5
/** How long a source may be quiet. The machines report every minute, GitHub only when something happens there (its nightly run at least). */
export const SILENT = { machine: 3 * MIN, device: 3 * MIN, errors: 20 * MIN, backup: 20 * MIN, github: 30 * HOUR }
export const ERRORS_OFTEN = 10 // times within the last half to whole hour
const REFUSED_FOR = 15 * MIN // a refused reporter is a problem until this long after its last refused post
const ERROR_QUIET = DAY // an error nobody saw for this long is over

export interface Finding { key: string; source: string; title: string; detail: string; link?: string; level: Level; after: number; since?: number }
export interface Problem { seq: number; key: string; source: string; title: string; detail: string; link: string; level: Level; since: number; ended: number | null; shown: number; mailed: number; muted: number }

export interface Usage { cpu?: number; memory?: number; files?: number; disks?: Record<string, number> }
export interface HostState { ts?: number; usage?: Usage; backup?: { at: number; last: number | null; problems: Record<string, string> } | null }
export interface Machine { id: string; name: string; nodes: string[]; seen: number; usage: Usage }
export interface NodesState { machines: Machine[]; counts: Record<string, number> }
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
  /** the open problems and their level, for the recovery margin */
  open: Map<string, Level>
  /** percent per day and machine disk, for "full in about N days" */
  disks: Record<string, Record<string, number>>
}

/** Our own machines that report by themselves, and the outside check that tells "down" from "the report stopped". */
export const HOSTS: Record<string, { name: string; outside: string }> = {
  server: { name: "Server", outside: "api" },
  db: { name: "Database", outside: "api" },
  console: { name: "Console", outside: "console" },
}
const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`

/** Days until a disk is full at the pace of the last days, or null when it is not filling up (or that is not known yet). */
export function daysLeft(days: Record<string, number> | undefined, percent: number): number | null {
  const known = Object.entries(days ?? {}).sort()
  if (known.length < 3) return null
  const [first, from] = known[0], span = (Date.parse(known.at(-1)![0]) - Date.parse(first)) / DAY
  const pace = (percent - from) / span
  return pace > 0.05 ? Math.max(1, Math.round((100 - percent) / pace)) : null
}

function usageFindings(w: World, id: string, name: string, usage: Usage, source = id): Finding[] {
  const out: Finding[] = []
  const over = (key: string, percent: number, line: number, open = w.open.has(key)) => percent >= (open ? line - MARGIN : line)
  const add = (key: string, rule: keyof typeof RULES, title: string, detail: string) => out.push({ key, source, title, detail, ...RULES[rule] })
  for (const [mount, percent] of Object.entries(usage.disks ?? {})) {
    const where = mount === "/" ? "" : ` (${mount})`, key = `disk:${id}:${mount}`
    const left = daysLeft(w.disks[`${id}:${mount}`], percent)
    const detail = `Machine.${left === null ? "" : ` Full in about ${plural(left, "day")}.`}`
    const title = `${name} disk${where} is ${Math.round(percent)}% full`
    if (id === "db" && over(key, percent, LINES.database_disk, w.open.get(key) === "now")) add(key, "database_disk_full", title, detail)
    else if (over(key, percent, LINES.disk)) add(key, "disk_high", title, detail)
  }
  if (usage.files !== undefined && over(`files:${id}`, usage.files, LINES.files)) add(`files:${id}`, "files_high", `${name} has ${Math.round(usage.files)}% of its files open`, "Machine. At 100% nothing new can open a file or a connection.")
  if (usage.memory !== undefined && over(`memory:${id}`, usage.memory, LINES.memory)) add(`memory:${id}`, "memory_high", `${name} memory is over ${LINES.memory - MARGIN}%`, "Machine.")
  if (usage.cpu !== undefined && over(`cpu:${id}`, usage.cpu, LINES.cpu)) add(`cpu:${id}`, "cpu_high", `${name} processor is over ${LINES.cpu - MARGIN}%`, "Machine.")
  return out
}

/** Down, or it was and has not been green since: a unit that passes once, or that nothing can check for a moment, is not over yet. */
const down = (w: World, u: Unit, key: string) => u.state === "major" || (w.open.has(key) && u.state !== "operational")

function siteFindings(w: World): Finding[] {
  const out: Finding[] = [], comps = new Map<string, Unit[]>()
  for (const u of w.units) if (!u.role && !u.device) comps.set(u.component, [...(comps.get(u.component) ?? []), u])
  for (const [id, units] of comps) {
    const red = units.filter((u) => down(w, u, `site:${id}`)), slow = units.filter((u) => u.state === "degraded")
    const say = (list: Unit[]) => `Site check. ${list.map((u) => u.name).join(", ")}.`
    if (red.length) out.push({ key: `site:${id}`, source: "site", title: `${units[0].component_name} is down`, detail: say(red), since: Math.min(...red.map((u) => u.since)), ...RULES.site_down })
    else if (slow.length) out.push({ key: `slow:${id}`, source: "site", title: `${units[0].component_name} is slow or partly failing`, detail: say(slow), since: Math.min(...slow.map((u) => u.since)), ...RULES.site_slow })
  }
  const site = [...comps.values()].flat()
  if (w.outside && site.length && site.every((u) => u.state === "delayed")) out.push({ key: "silent:site", source: "site", title: "The outside checks stopped", detail: "Site check. It cannot reach the internet, or has not run.", since: Math.min(...site.map((u) => u.since)), ...RULES.report_stopped })
  return out
}

function nodeFindings(w: World, machines: Machine[]): Finding[] {
  const out: Finding[] = [], regions = new Map<string, Unit[]>()
  for (const u of w.units) if (u.role && !u.device) regions.set(u.region!, [...(regions.get(u.region!) ?? []), u])
  const kinds = { edge: "Edges", relay: "Relays" }
  for (const [region, units] of regions) {
    const dead = (["edge", "relay"] as const).filter((role) => { const mine = units.filter((u) => u.role === role); return mine.length > 0 && mine.every((u) => down(w, u, `region:${region}`)) })
    if (dead.length) out.push({ key: `region:${region}`, source: "nodes", title: `${dead.length === 2 ? "Edges and relays" : kinds[dead[0]]} in ${units[0].region_name} are down`, detail: "Machine. No answer from outside.", since: Math.min(...units.filter((u) => dead.includes(u.role!)).map((u) => u.since)), ...RULES.region_down })
    for (const u of units) if (!dead.includes(u.role!) && u.state === "degraded" && !w.open.has(`node:${u.id}`)) out.push({ key: `slow:${u.id}`, source: "nodes", title: `${u.role === "edge" ? "Edge" : "Relay"} ${u.name} is slow`, detail: "Machine.", since: u.since, ...RULES.site_slow })
    for (const u of units) if (!dead.includes(u.role!) && down(w, u, `node:${u.id}`)) out.push({ key: `node:${u.id}`, source: "nodes", title: `${u.role === "edge" ? "Edge" : "Relay"} ${u.name} is not answering`, detail: "Machine. No answer from outside.", since: u.since, ...RULES.node_down })
  }
  const answers = (m: Machine) => !w.units.some((u) => !u.device && u.role && u.state === "major" && m.nodes.includes(u.id.slice(u.role.length + 1)))
  for (const m of machines) if (w.now - m.seen > SILENT.machine && answers(m))
    out.push({ key: `silent:${m.id}`, source: "nodes", title: `${m.name} stopped reporting`, detail: "Machine. It still answers from outside.", since: m.seen, ...RULES.report_stopped })
  return out
}

function deviceFindings(w: World): Finding[] {
  const out: Finding[] = []
  for (const u of w.units) if (u.device && !u.line && down(w, u, `probe:${u.id}`))
    out.push({ key: `probe:${u.id}`, source: `probe:${u.device}`, title: `${u.component_name}: ${u.name} fails`, detail: `Probe ${u.device}.`, since: u.since, ...RULES.probe_failed })
  for (const [id, { state }] of w.sources) if (id.startsWith("probe:"))
    for (const [step, line] of Object.entries(state as ProbeState)) out.push({ key: `${id}:${step}`, source: id, title: `Probe step ${step} fails`, detail: `Probe ${id.slice(6)}. ${line.text}`, since: line.at, ...RULES.probe_failed })
  return out
}

function gitHubFindings(s: GitHubState): Finding[] {
  const red = Object.entries(s.runs ?? {}).filter(([, r]) => !r.ok)
  return [
    ...(red.length ? [{ key: "tests", source: "github", title: "Tests fail on main", detail: `GitHub. ${red.map(([, r]) => r.name).join(", ")}.`, link: red[0][1].url, since: Math.min(...red.map(([, r]) => r.at)), ...RULES.tests_red }] : []),
    ...Object.entries(s.issues ?? {}).map(([n, i]) => ({ key: `issue:${n}`, source: "github", title: i.title, detail: `GitHub issue ${n}.`, link: i.url, since: i.at, ...RULES.issue_new })),
  ]
}

const errorRate = (i: ErrorIssue) => i.counts[2] - i.counts[0]
function errorFindings(w: World, s: ErrorsState): Finding[] {
  return Object.entries(s.issues ?? {}).flatMap(([id, i]): Finding[] => {
    if (i.opened === undefined || w.now - i.last > ERROR_QUIET) return []
    const rule = i.often ? RULES.error_often : i.back ? RULES.error_back : RULES.error_new
    const detail = i.often ? `Errors. ${errorRate(i)} times in the last hour.` : i.back ? "Errors. It was solved and came back." : "Errors. New."
    return [{ key: `error:${id}`, source: "errors", title: i.title, detail, link: i.url, since: i.opened, ...rule }]
  })
}

const DEPLOYS = {
  rolled_back: ["A deploy was rolled back", "The previous version serves again."],
  not_rolled_back: ["A failed deploy is still live", "It could not be rolled back. Deploy a fix, or finish the rollback by hand."],
  held: ["A deploy needs a look", "What was switched could not be checked. Nothing was rolled back."],
} as const

const COUNTS: Record<string, [string, string]> = {
  stuck_operations: ["operation is stuck", "operations are stuck"],
  unsent_mail: ["email could not be sent", "emails could not be sent"],
  uncertain_billing: ["billing change has an unknown outcome", "billing changes have an unknown outcome"],
  dns_records_kept: ["old certificate text stays in DNS beside a record Paperboat did not make", "old certificate texts stay in DNS beside records Paperboat did not make"],
  nodes_near_traffic_limit: ["node is near its monthly traffic limit", "nodes are near their monthly traffic limit"],
}

/** Everything wrong right now, worst first. */
export function findings(w: World): Finding[] {
  const at = <T>(id: string) => (w.sources.get(id)?.state ?? {}) as T
  const out = [...siteFindings(w)]
  const nodes = w.sources.get("nodes"), nodesState = at<Partial<NodesState>>("nodes")
  const isDown = (component: string) => out.some((f) => f.key === `site:${component}`)
  // While the server's own summary is missing, the ages in it say nothing about the nodes: only the outside checks do.
  const summaryLate = nodes !== undefined && w.now - nodes.seen > SILENT.machine
  out.push(...nodeFindings(w, summaryLate ? [] : nodesState.machines ?? []))
  if (summaryLate && !isDown("api")) out.push({ key: "silent:nodes", source: "nodes", title: "The server stopped sending its summary", detail: "Server. The site still answers. Usage of the edges and relays is not known.", since: nodes.seen, ...RULES.report_stopped })
  for (const [id, host] of Object.entries(HOSTS)) {
    const source = w.sources.get(id)
    if (!source) continue
    const s = source.state as HostState
    if (w.now - source.seen > SILENT.machine) {
      const down = isDown(host.outside)
      out.push({ key: `silent:${id}`, source: id, title: down ? `${host.name} is not answering` : `${host.name} stopped reporting`, detail: down ? "Machine. No report, and no answer from outside." : "Machine. The site still answers.", since: source.seen, ...(down ? RULES.machine_down : RULES.report_stopped) })
    } else {
      out.push(...usageFindings(w, id, host.name, s.usage ?? {}))
      if (id === "db") {
        for (const [check, text] of Object.entries(s.backup?.problems ?? {})) out.push({ key: `backup:${check}`, source: "db", title: BACKUPS[check] ?? "Backups have a problem", detail: `Backups. ${text}.`, ...RULES.backup })
        if (s.backup && w.now - s.backup.at > SILENT.backup) out.push({ key: "silent:backup", source: "db", title: "The backup check stopped", detail: "Backups. The database still reports.", since: s.backup.at, ...RULES.report_stopped })
      }
    }
  }
  if (!summaryLate) {
    for (const m of nodesState.machines ?? []) if (w.now - m.seen <= SILENT.machine) out.push(...usageFindings(w, m.id, m.name, m.usage, `machine:${m.id}`))
    for (const [k, n] of Object.entries(nodesState.counts ?? {})) if (n > 0 && COUNTS[k]) out.push({ key: `count:${k}`, source: "nodes", title: `${n} ${COUNTS[k][n === 1 ? 0 : 1]}`, detail: "Server.", ...RULES.queue })
    for (const [k, n] of Object.entries(nodesState.counts ?? {})) {
      const region = k.startsWith("ports:") ? k.slice(6) : "", key = `count:${k}`
      const over = (line: number, open: boolean) => n >= (open ? line - MARGIN : line)
      if (region && over(LINES.ports, w.open.has(key))) out.push({ key, source: "nodes", title: `${w.units.find((u) => u.region === region)?.region_name ?? region} has ${n}% of its public port numbers in use`, detail: "Server. At 100% no new TCP or UDP tunnel can get a number there. Adding edges takes days.", ...(over(LINES.ports_full, w.open.get(key) === "now") ? RULES.ports_full : RULES.ports_high) })
    }
  }
  out.push(...deviceFindings(w))
  const seen = (id: string, name: string, what: string, limit: number) => { const s = w.sources.get(id); if (s && w.now - s.seen > limit) out.push({ key: `silent:${id}`, source: id, title: `${name} stopped reporting`, detail: what, since: s.seen, ...RULES.report_stopped }) }
  for (const id of w.sources.keys()) if (id.startsWith("device:")) seen(id, `Probe ${id.slice(7)}`, "Probe.", SILENT.device)
  out.push(...gitHubFindings(at("github")), ...errorFindings(w, at("errors")))
  seen("github", "GitHub", "GitHub. No news from it, not even the nightly tests.", SILENT.github)
  seen("errors", "Error tracking", "Errors. It does not answer.", SILENT.errors)
  const deploy = at<DeployState>("deploy")
  if (deploy.result && deploy.result !== "kept") out.push({ key: "deploy", source: "deploy", title: DEPLOYS[deploy.result][0], detail: `Release. ${deploy.what ?? ""}. ${DEPLOYS[deploy.result][1]}${deploy.reason ? ` Cause: ${deploy.reason}` : ""}`, since: deploy.at, ...RULES.deploy })
  for (const [name, r] of Object.entries(at<RefusedState>("refused"))) if (w.now - r.at <= REFUSED_FOR) out.push({ key: `refused:${name}`, source: "refused", title: `Reports from ${name} are refused`, detail: `Reports. ${r.why}.`, ...RULES.refused })
  const drill = at<DrillState>("drill")
  if ((drill.until ?? 0) > w.now) for (const [i, p] of (drill.problems ?? []).entries()) out.push({ key: `drill:${i}`, source: "drill", title: p.title, detail: p.detail, level: p.level, after: 0 })
  return out
}
const BACKUPS: Record<string, string> = { backup_archiver: "The database change log is not archived", backup_wal: "The database change log fills the disk", backup_fresh: "Backups are failing" }

/** A source that went quiet says nothing about its own problems: they stay open, unchanged, until it reports again. */
export function held(p: Pick<Problem, "key" | "source">, w: World): boolean {
  if (p.key.startsWith("silent:")) return false
  const machine = p.source.startsWith("machine:") ? ((w.sources.get("nodes")?.state as Partial<NodesState> | undefined)?.machines ?? []).find((m) => p.source === `machine:${m.id}`) : undefined
  if (machine) return w.now - machine.seen > SILENT.machine
  const s = w.sources.get(p.source)
  const limit = p.source === "errors" ? SILENT.errors : p.source in HOSTS || p.key.startsWith("count:") ? SILENT.machine : Infinity
  return s !== undefined && w.now - s.seen > limit
}

export interface Step { insert: (Finding & { since: number; shown: number })[]; update: (Pick<Problem, "seq" | "source" | "title" | "detail" | "link" | "level" | "shown" | "mailed"> & { key: string })[]; end: Problem[]; drop: Problem[] }

/** What changes in the problem list. A finding that has not lasted long enough is kept but not shown; if it goes away first, it never was a problem. */
export function advance(open: Problem[], found: Finding[], w: World): Step {
  const step: Step = { insert: [], update: [], end: [], drop: [] }
  const byKey = new Map(open.map((p) => [p.key, p]))
  for (const f of found) {
    const p = byKey.get(f.key)
    byKey.delete(f.key)
    const since = p?.since ?? Math.min(f.since ?? w.now, w.now), shown = p?.shown || w.now - since >= f.after ? 1 : 0
    if (!p) { step.insert.push({ ...f, since, shown }); continue }
    if (p.title !== f.title || p.detail !== f.detail || p.link !== (f.link ?? "") || p.level !== f.level || p.shown !== shown)
      step.update.push({ seq: p.seq, key: p.key, source: p.source, title: f.title, detail: f.detail, link: f.link ?? "", level: f.level, shown, mailed: p.mailed })
  }
  for (const p of byKey.values()) if (!held(p, w)) step[p.shown ? "end" : "drop"].push(p)
  return step
}

export const MAILED = { no: 0, morning: 1, now: 2 }
export const MAIL_GAP = 10 * MIN // between two mails about things that are wrong now
export const SETTLE = MIN, GROUP_WAIT = 3 * MIN // things that start together make one mail: wait until nothing new has started for a minute, at most three
export const MORNING_UTC = 2.5 * HOUR // 08:00 in India

/** The problems to mail now, or [] when there are none or it is not time yet. */
export function dueNow(open: Problem[], lastMail: number, now: number): Problem[] {
  const urgent = open.filter((p) => p.level === "now" && p.mailed < MAILED.now && !p.muted), due = urgent.filter((p) => p.shown)
  if (due.length === 0 || now - lastMail < MAIL_GAP) return []
  const starts = urgent.map((p) => p.since), settled = urgent.every((p) => p.shown) && now - Math.max(...starts) >= SETTLE
  return settled || now - Math.min(...starts) >= GROUP_WAIT ? due : []
}

/** The morning mail's problems: what is new since the last one, with whatever urgent thing is still open; [] when nothing new is open. */
export function dueMorning(open: Problem[]): Problem[] {
  const list = open.filter((p) => p.shown && !p.muted && p.level !== "later")
  return list.some((p) => p.level === "today" && p.mailed === MAILED.no) ? list : []
}
export const morningOf = (now: number) => new Date(now - MORNING_UTC).toISOString().slice(0, 10)
