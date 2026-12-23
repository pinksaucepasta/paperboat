import { WINDOW_MS } from "./decide.ts"
import { alertMailEnabled, sendProblems } from "./mail.ts"
import { advance, dueMorning, dueNow, ERRORS_OFTEN, findings, HOSTS, MAILED, morningOf, SILENT, type DeployState, type ErrorIssue, type ErrorsState, type GitHubState, type HostState, type Machine, type NodesState, type Problem, type RefusedState, type Unit, type Usage, type World } from "./problems.ts"
import type { Answer } from "./alerts.ts"
import type { Decided } from "./store.ts"
import type { Catalog, Env } from "./types.ts"

// The one place every source of trouble reports to. A source keeps only its latest state (one row in `sources`), so writes do not grow
// with history; the cron turns those states into problems (lib/problems.ts) once a minute and mails them.
const KEEP_FIXED = 14 * 86_400_000
const SKEW_MS = 120_000
export const REPORT_MAX = 16_384, WEBHOOK_MAX = 512_000
const REFUSED_EVERY = 5 * 60_000

type SourceRow = { id: string; seen: number; state: string }
const parse = <T>(text: string | undefined | null): T => { try { return (JSON.parse(text ?? "{}") ?? {}) as T } catch { return {} as T } }
const oneLine = (v: unknown, max: number) => (typeof v === "string" ? v.replace(/[\u0000-\u001f\u007f]+/g, " ").trim().slice(0, max) : "")
const percent = (v: unknown): number | undefined => (typeof v === "number" && Number.isFinite(v) && v >= 0 && v <= 100 ? Math.round(v) : undefined)
const time = (v: unknown, now: number) => { const t = typeof v === "number" ? v : Date.parse(String(v)); return Number.isFinite(t) ? Math.min(Math.max(t, 0), now) : now }
const link = (v: unknown) => (typeof v === "string" && v.length <= 300 && URL.canParse(v) && new URL(v).protocol === "https:" ? v : "")

/** Replace a source's state. */
export const putSource = (db: D1Database, id: string, seen: number, state: unknown) =>
  db.prepare("INSERT INTO sources (id, seen, state) VALUES (?, ?, ?) ON CONFLICT(id) DO UPDATE SET seen = excluded.seen, state = excluded.state").bind(id, seen, JSON.stringify(state))

/** Percentages a machine may report about itself; anything else in it is dropped. */
export function parseUsage(v: unknown): Usage {
  const u = (v && typeof v === "object" ? v : {}) as Record<string, unknown>, disks: Record<string, number> = {}
  const list = u.disks && typeof u.disks === "object" ? Object.entries(u.disks as object).slice(0, 16) : []
  for (const [mount, p] of list) { const n = percent(p); if (/^\/[\w./-]{0,63}$/.test(mount) && n !== undefined) disks[mount] = n }
  return { cpu: percent(u.cpu), memory: percent(u.memory), files: percent(u.files), disks }
}

/** The server's summary of its managed machines, beside the node list (lib/nodes.ts). A malformed entry is dropped, the rest is kept. */
export function parseSummary(body: unknown, now: number): NodesState {
  const data = (body as { data?: { machines?: unknown; counts?: unknown } } | null)?.data
  const machines = (Array.isArray(data?.machines) ? data.machines.slice(0, 200) : []).flatMap((m: Record<string, unknown>): Machine[] => {
    const id = oneLine(m?.id, 64), name = oneLine(m?.name, 80), age = Number(m?.age_seconds)
    if (!id || !name || !Number.isFinite(age) || age < 0) return []
    return [{ id, name, nodes: (Array.isArray(m.nodes) ? m.nodes : []).filter((n): n is string => typeof n === "string" && n.length <= 128).slice(0, 8), seen: now - age * 1000, usage: parseUsage(m.usage) }]
  })
  const counts = Object.fromEntries(Object.entries((data?.counts ?? {}) as object).filter(([k, n]) => /^([a-z_]{1,40}|ports:[a-z0-9_-]{1,64})$/.test(k) && Number.isSafeInteger(n) && (n as number) >= 0).slice(0, 100)) as Record<string, number>
  return { machines, counts }
}

const hex = (s: string) => Uint8Array.from(s.match(/../g) ?? [], (b) => parseInt(b, 16))
async function hmacIs(key: string, message: string, signature: string): Promise<boolean> {
  if (!key || !/^[0-9a-f]{64}$/.test(signature)) return false
  const k = await crypto.subtle.importKey("raw", new TextEncoder().encode(key), { name: "HMAC", hash: "SHA-256" }, false, ["verify"])
  return crypto.subtle.verify("HMAC", k, hex(signature), new TextEncoder().encode(message))
}

/** A signed report that was turned away is itself a problem on the page, never a mail: a stranger can cause one. `name`: one of ours, else null (all others share one entry). At most one write in five minutes for each. */
export async function refused(env: Env, name: string | null, why: string, now: number): Promise<void> {
  const id = name ?? "an unknown name"
  const row = await env.DB.prepare("SELECT state FROM sources WHERE id = 'refused'").first<{ state: string }>()
  const state = parse<RefusedState>(row?.state)
  if (state[id] && now - state[id].at < REFUSED_EVERY) return
  for (const [k, r] of Object.entries(state)) if (now - r.at > 3_600_000) delete state[k]
  await putSource(env.DB, "refused", now, { ...state, [id]: { why: oneLine(why, 80), at: now } }).run()
}

function hostKeys(env: Env): Record<string, string> {
  const keys = parse<Record<string, unknown>>(env.HOST_KEYS)
  return Object.fromEntries(Object.entries(keys).filter(([k, v]) => (k in HOSTS || k === "deploy") && typeof v === "string" && v.length >= 32)) as Record<string, string>
}

const BACKUP_CHECKS = ["backup_archiver", "backup_wal", "backup_fresh"]
const RESULTS = ["kept", "rolled_back", "not_rolled_back", "held"]
/** What one host may say, and only about itself: its usage, the database its backups too, the deploy scripts the outcome of a deploy. */
function hostState(host: string, data: Record<string, unknown>, now: number): HostState | DeployState | null {
  const ts = data.ts as number
  if (host === "deploy") {
    const d = data.deploy as Record<string, unknown> | undefined
    return d && RESULTS.includes(d.result as string) ? { ts, result: d.result as DeployState["result"], what: oneLine(d.what, 200), reason: oneLine(d.reason, 300), at: now } : null
  }
  if (!data.usage || typeof data.usage !== "object") return null
  const out: HostState = { ts, usage: parseUsage(data.usage) }
  const b = host === "db" ? (data.backup as Record<string, unknown> | undefined) : undefined
  if (b && typeof b === "object") {
    const wrong = (b.problems && typeof b.problems === "object" ? b.problems : {}) as Record<string, unknown>
    out.backup = { at: now, last: typeof b.last === "number" && Number.isFinite(b.last) ? time(b.last * 1000, now) : null, problems: Object.fromEntries(BACKUP_CHECKS.filter((c) => wrong[c]).map((c) => [c, oneLine(wrong[c], 200)])) }
  }
  return out
}

/** POST /api/report: `HMAC-SHA256(host key, "<host>\n<ts>\n<body>")` in x-status-signature. A copy of an older report is refused by its time. */
export async function postReport(env: Env, request: Request, body: string, now: number): Promise<Answer> {
  if (!env.HOST_KEYS) return { status: 404, body: { error: "not found" } }
  if (body.length > REPORT_MAX) return { status: 413, body: { error: "too large" } }
  const data = parse<Record<string, unknown>>(body), keys = hostKeys(env), host = typeof data.host === "string" && Object.hasOwn(keys, data.host) ? data.host : null
  const no = async (status: number, error: string): Promise<Answer> => { await refused(env, host, error, now); return { status, body: { error } } }
  const signature = request.headers.get("x-status-signature") ?? ""
  if (!/^[0-9a-f]{64}$/.test(signature)) return { status: 401, body: { error: "bad signature" } } // not one of ours: not worth a write
  if (host === null) return no(401, "unknown name")
  if (!(await hmacIs(keys[host], `${host}\n${data.ts}\n${body}`, signature))) return no(401, "bad signature")
  if (typeof data.ts !== "number" || Math.abs(now - data.ts) > SKEW_MS) return no(401, "its clock is wrong")
  const state = hostState(host, data, now)
  if (!state) return no(400, "malformed report")
  // The last backup answer stays when this report carries none; the time guard is in the write, so two copies cannot both pass.
  const done = await env.DB.prepare("INSERT INTO sources (id, seen, state) VALUES (?1, ?2, ?3) ON CONFLICT(id) DO UPDATE SET seen = excluded.seen, state = json_set(excluded.state, '$.backup', json(coalesce(json_extract(excluded.state, '$.backup'), json_extract(sources.state, '$.backup'), 'null'))) WHERE coalesce(json_extract(sources.state, '$.ts'), 0) < ?4")
    .bind(host, now, JSON.stringify(state), data.ts).run()
  return done.meta.changes > 0 ? { status: 200, body: { ok: true } } : { status: 409, body: { error: "replayed" } }
}

/** POST /api/github: GitHub's webhook, signed with its secret. Issues and the workflow runs of main; every accepted event also says GitHub still reports. */
export async function postGitHub(env: Env, request: Request, body: string, now: number): Promise<Answer> {
  if (!env.GITHUB_WEBHOOK_SECRET) return { status: 404, body: { error: "not found" } }
  if (body.length > WEBHOOK_MAX) return { status: 413, body: { error: "too large" } }
  const header = request.headers.get("x-hub-signature-256") ?? ""
  if (!/^sha256=[0-9a-f]{64}$/.test(header)) return { status: 401, body: { error: "bad signature" } }
  if (!(await hmacIs(env.GITHUB_WEBHOOK_SECRET, body, header.slice(7)))) { await refused(env, "GitHub", "bad signature", now); return { status: 401, body: { error: "bad signature" } } }
  const event = request.headers.get("x-github-event"), data = parse<Record<string, any>>(body)
  const db = env.DB, first = db.prepare("INSERT INTO sources (id, seen, state) VALUES ('github', ?1, '{}') ON CONFLICT(id) DO UPDATE SET seen = ?1 WHERE seen < ?1 - 300000").bind(now)
  const run = event === "workflow_run" && data.action === "completed" ? data.workflow_run : null
  const issue = event === "issues" ? data.issue : null
  const writes = [first]
  if (run && run.head_branch === data.repository?.default_branch && ["push", "schedule", "workflow_dispatch"].includes(run.event) && Number.isSafeInteger(run.workflow_id) && Number.isSafeInteger(run.run_number) && ["success", "failure", "timed_out", "startup_failure"].includes(run.conclusion)) {
    const path = `$.runs."${run.workflow_id}"`, ok = run.conclusion === "success", n = run.run_number * 100 + Math.min(99, Number(run.run_attempt) || 1)
    // Since the first red run, not the newest; a run that ends after a newer one says nothing.
    writes.push(db.prepare("UPDATE sources SET state = json_set(state, ?1, json_object('n', ?2, 'name', ?3, 'ok', json(?4), 'url', ?5, 'at', CASE WHEN json_extract(state, ?1 || '.ok') = json(?4) THEN json_extract(state, ?1 || '.at') ELSE ?6 END)) WHERE id = 'github' AND coalesce(json_extract(state, ?1 || '.n'), 0) < ?2")
      .bind(path, n, oneLine(run.name, 60) || "A workflow", ok ? "true" : "false", link(run.html_url), now))
  } else if (issue && Number.isSafeInteger(issue.number) && !issue.pull_request) {
    const path = `$.issues."${issue.number}"`, title = oneLine(issue.title, 140)
    // "main is red" issues are opened by the same failed run the workflow_run event already told us about.
    if ((data.action === "opened" || data.action === "reopened") && !title.startsWith("main is red:"))
      writes.push(db.prepare("UPDATE sources SET state = json_set(state, ?1, json(?2)) WHERE id = 'github' AND (SELECT count(*) FROM json_each(state, '$.issues')) < 50").bind(path, JSON.stringify({ title: title || "Issue without a title", url: link(issue.html_url), at: now })))
    else if (["closed", "deleted", "transferred"].includes(data.action)) writes.push(db.prepare("UPDATE sources SET state = json_remove(state, ?1) WHERE id = 'github' AND json_extract(state, ?1) IS NOT NULL").bind(path))
  }
  await db.batch(writes)
  return { status: 200, body: { ok: true } }
}

/** The error tracker's open and solved issues, asked every five minutes: its webhooks are unsigned and fire once in an issue's life. */
export async function refreshErrors(env: Env, now: number): Promise<void> {
  if (!env.ERRORS_URL || !env.ERRORS_TOKEN) return
  const ask = async (query: string): Promise<Record<string, any>[]> => {
    const url = new URL(env.ERRORS_URL!)
    url.search = new URLSearchParams({ query, sort: "-last_seen", limit: "50" }).toString()
    const res = await fetch(url, { headers: { authorization: `Bearer ${env.ERRORS_TOKEN}` }, signal: AbortSignal.timeout(8000), redirect: "manual" })
    const list = res.ok ? await res.json() : null
    if (!Array.isArray(list)) throw new Error(`error tracker answered ${res.status}`)
    // Without these every issue would look new and quiet: better no answer, which is a problem on the page after a while.
    if (!list.every((i) => [i?.count, Date.parse(i?.firstSeen), Date.parse(i?.lastSeen)].every((n) => n != null && Number.isFinite(Number(n))))) throw new Error("the error tracker's issues have no count or dates")
    return list
  }
  const [open, solved, row] = await Promise.all([ask("is:unresolved"), ask("is:resolved"), env.DB.prepare("SELECT state FROM sources WHERE id = 'errors'").first<{ state: string }>()])
  await putSource(env.DB, "errors", now, nextErrors(row ? parse<ErrorsState>(row.state) : null, open, solved, now, new URL(env.ERRORS_URL).origin)).run()
}

/** The first look only learns what is already there: an issue counts as new when it was first seen after that. */
export function nextErrors(old: ErrorsState | null, open: Record<string, any>[], solved: Record<string, any>[], now: number, origin: string): ErrorsState {
  const since = old?.since ?? now, wasSolved = new Set(old?.resolved ?? [])
  const id = (i: Record<string, any>) => (/^\d{1,18}$/.test(String(i?.id)) ? String(i.id) : "")
  const issues: Record<string, ErrorIssue> = {}
  for (const i of open) {
    const key = id(i)
    if (!key) continue
    const before = old?.issues?.[key], count = Number(i.count) || 0, last = time(i.lastSeen, now), first = time(i.firstSeen, now)
    if (now - last > 86_400_000) continue
    let counts = before?.counts ?? ([before || first < since ? count : 0, now, count, now] as ErrorIssue["counts"])
    if (now - counts[3] >= 30 * 60_000) counts = [counts[2], counts[3], count, now]
    else counts = [counts[0], counts[1], Math.max(count, counts[2]), counts[3]]
    const back = before?.back ?? (wasSolved.has(key) ? now : undefined)
    const rate = counts[2] - counts[0], often = rate >= ERRORS_OFTEN || (before?.often === true && rate > 0)
    const opened = before?.opened ?? (first >= since || back || often ? now : undefined)
    issues[key] = { title: oneLine(i.title, 140) || "Error without a title", url: `${origin}/${oneLine(i.organization?.slug ?? "", 40) || "paperboat"}/issues/${key}`, first, last, counts, back, opened, often }
  }
  return { since, issues, resolved: solved.map(id).filter(Boolean) }
}

/** The alert lines of a probe device's canary (lib/alerts.ts stores the log): red adds the step, recovered removes it. */
export function probeLines(db: D1Database, vantage: string, lines: { kind: string; step: string; text: string; at: string }[], now: number): D1PreparedStatement[] {
  const id = `probe:${vantage}`
  return [
    db.prepare("INSERT OR IGNORE INTO sources (id, seen, state) VALUES (?, ?, '{}')").bind(id, now),
    ...lines.map((l) => l.kind === "red"
      ? db.prepare("UPDATE sources SET seen = ?3, state = json_insert(state, ?2, json(?4)) WHERE id = ?1").bind(id, `$."${l.step}"`, now, JSON.stringify({ text: oneLine(l.text, 200), at: time(l.at, now) })) // one failure is one problem, since its first line
      : db.prepare("UPDATE sources SET seen = ?3, state = json_remove(state, ?2) WHERE id = ?1").bind(id, `$."${l.step}"`, now)),
  ]
}

function units(cat: Catalog, decided: Decided): Unit[] {
  return cat.components.flatMap((c) => c.units.map((u): Unit => ({
    id: u.id, name: u.name ?? u.id, state: decided.get(u.id)?.state ?? "delayed", since: decided.get(u.id)?.since ?? 0, component: c.id, component_name: c.name,
    ...(c.nodes ? { role: c.nodes.role, region: u.host?.region, region_name: u.host?.region_name } : {}), ...(u.device ? { device: u.device } : {}), ...(u.line ? { line: true } : {}),
  })))
}

const readHub = (db: D1Database) => [
  db.prepare("SELECT id, seen, state FROM sources"),
  db.prepare("SELECT * FROM problems WHERE ended IS NULL ORDER BY seq"),
  db.prepare("SELECT k, v FROM kv WHERE k IN ('disks', 'mailed_now', 'mailed_morning')"),
]

/** What the devices last said, as sources: their reports live in `reports`, not in `sources`. */
function world(cat: Catalog, decided: Decided, rows: SourceRow[], open: Problem[], disks: World["disks"], heard: Map<string, number>, outside: boolean, now: number): World {
  const sources = new Map(rows.map((r) => [r.id, { seen: r.seen, state: parse<unknown>(r.state) }]))
  for (const d of cat.vantages.slice(1)) sources.set(`device:${d}`, { seen: heard.get(d) ?? now - WINDOW_MS, state: {} })
  return { now, units: units(cat, decided), outside, sources, open: new Map(open.map((p) => [p.key, p.level])), disks }
}

/** One cron minute of the hub: sources and unit states become problems, problems become mail. `heard`: each probe device's newest report. */
export async function runHub(env: Env, cat: Catalog, decided: Decided, heard: Map<string, number>, now: number): Promise<void> {
  const db = env.DB
  const [src, opened, marks] = await db.batch<Record<string, unknown>>(readHub(db))
  const rows = src.results as unknown as SourceRow[], open = opened.results as unknown as Problem[]
  const mark = new Map((marks.results as { k: string; v: string }[]).map((r) => [r.k, r.v]))
  const writes: D1PreparedStatement[] = []
  const put = (k: string, v: string) => db.prepare("INSERT INTO kv (k, v) VALUES (?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v").bind(k, v)
  // A source that is set up but has never reported counts as silent from now on, not as fine.
  const expected = [...Object.keys(hostKeys(env)).filter((h) => h !== "deploy"), ...(env.STATUS_NODES_URL && env.STATUS_NODES_TOKEN ? ["nodes"] : []), ...(env.GITHUB_WEBHOOK_SECRET ? ["github"] : []), ...(env.ERRORS_URL && env.ERRORS_TOKEN ? ["errors"] : [])]
  for (const id of expected) if (!rows.some((r) => r.id === id)) { rows.push({ id, seen: now, state: "{}" }); writes.push(db.prepare("INSERT OR IGNORE INTO sources (id, seen, state) VALUES (?, ?, '{}')").bind(id, now)) }
  // And one whose key or address was taken away is not watched any more.
  const gone = rows.filter((r) => (r.id in HOSTS || ["nodes", "github", "errors"].includes(r.id) ? !expected.includes(r.id) : r.id.startsWith("probe:") && !cat.vantages.includes(r.id.slice(6))))
  for (const r of gone) { rows.splice(rows.indexOf(r), 1); writes.push(db.prepare("DELETE FROM sources WHERE id = ?").bind(r.id)) }

  const disks = parse<World["disks"]>(mark.get("disks"))
  if (keepDisks(disks, rows, now)) writes.push(put("disks", JSON.stringify(disks)))
  const w = world(cat, decided, rows, open, disks, heard, Boolean(env.NET_CHECK_URL), now)
  const step = advance(open, findings(w), w)
  const at = new Date(now).toISOString()
  // What wakes an agent (tools/probe/alerts_relay.py): our own key, source, level and link, never a title, which strangers can write. GitHub's
  // problems are not in it: the relay reads the issues our CI opens itself.
  const loud = (p: { shown: number | boolean; level: Problem["level"]; source: string }) => Boolean(p.shown) && p.level !== "later" && p.source !== "github"
  const log = (kind: "red" | "recovered", p: { key: string; source: string; level: string; link?: string }) => db.prepare("INSERT OR IGNORE INTO alerts (vantage, id, kind, step, text, at, received) VALUES ('status', ?, ?, ?, ?, ?, ?)").bind(`${kind}-${now}-${p.key}`.slice(0, 120), kind, p.key.slice(0, 64), `${kind === "red" ? "open" : "solved"}: ${p.key} (${p.source}, ${p.level})${p.link ? ` ${p.link}` : ""}`.slice(0, 500), at, now)
  for (const f of step.insert) {
    writes.push(db.prepare("INSERT OR IGNORE INTO problems (key, source, title, detail, link, level, since, shown) VALUES (?, ?, ?, ?, ?, ?, ?, ?)").bind(f.key, f.source, f.title, f.detail, f.link ?? "", f.level, f.since, f.shown))
    if (loud(f)) writes.push(log("red", f))
  }
  for (const u of step.update) {
    writes.push(db.prepare("UPDATE problems SET title = ?, detail = ?, link = ?, level = ?, shown = ? WHERE seq = ?").bind(u.title, u.detail, u.link, u.level, u.shown, u.seq))
    if (loud(u) && !loud(open.find((p) => p.seq === u.seq)!)) writes.push(log("red", u))
  }
  for (const p of step.end) writes.push(db.prepare("UPDATE problems SET ended = ? WHERE seq = ? AND ended IS NULL").bind(now, p.seq), ...(loud(p) ? [log("recovered", p)] : []))
  for (const p of step.drop) writes.push(db.prepare("DELETE FROM problems WHERE seq = ?").bind(p.seq))
  if (step.end.length) writes.push(db.prepare("DELETE FROM problems WHERE ended < ?").bind(now - KEEP_FIXED))
  if (writes.length) await db.batch(writes)
  await mailProblems(env, step.insert.length || step.update.length || step.end.length || step.drop.length ? null : open, Number(mark.get("mailed_now") ?? 0), mark.get("mailed_morning") ?? "", now)
}

/** One percentage a day for every disk, for eight days. True when today's are new. */
function keepDisks(disks: World["disks"], rows: SourceRow[], now: number): boolean {
  const today = new Date(now).toISOString().slice(0, 10), seen: [string, Usage | undefined][] = []
  for (const r of rows) {
    if (now - r.seen > SILENT.machine) continue
    if (r.id in HOSTS) seen.push([r.id, parse<HostState>(r.state).usage])
    if (r.id === "nodes") for (const m of parse<Partial<NodesState>>(r.state).machines ?? []) seen.push([m.id, m.usage])
  }
  let changed = false
  for (const [id, usage] of seen) for (const [mount, p] of Object.entries(usage?.disks ?? {})) {
    const days = (disks[`${id}:${mount}`] ??= {})
    if (days[today] !== undefined) continue
    days[today] = p
    changed = true
    for (const d of Object.keys(days).sort().slice(0, -8)) delete days[d]
  }
  if (changed) for (const k of Object.keys(disks)) if (Object.keys(disks[k]).sort().at(-1)! < new Date(now - 8 * 86_400_000).toISOString().slice(0, 10)) delete disks[k]
  return changed
}

/** A mail counts as sent only when the provider took it: a failed one is tried again next minute. */
async function mailProblems(env: Env, known: Problem[] | null, lastMail: number, lastMorning: string, now: number): Promise<void> {
  if (!alertMailEnabled(env)) return
  const db = env.DB, morning = morningOf(now)
  if (known && !known.some((p) => p.mailed < MAILED.now && !p.muted && p.level !== "later") && lastMorning === morning) return
  const open = known ?? ((await db.prepare("SELECT * FROM problems WHERE ended IS NULL ORDER BY seq").all()).results as unknown as Problem[])
  const put = (k: string, v: string) => db.prepare("INSERT INTO kv (k, v) VALUES (?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v").bind(k, v)
  const sent = (list: Problem[], level: number) => db.prepare("UPDATE problems SET mailed = max(mailed, ?) WHERE seq IN (SELECT value FROM json_each(?))").bind(level, JSON.stringify(list.map((p) => p.seq)))
  const urgent = dueNow(open, lastMail, now)
  if (urgent.length) {
    await sendProblems(env, urgent, "now", now)
    await db.batch([sent(urgent, MAILED.now), put("mailed_now", String(now))])
  }
  if (lastMorning !== morning) {
    const list = dueMorning(open)
    if (list.length) await sendProblems(env, list, "morning", now)
    await db.batch([put("mailed_morning", morning), ...(list.length ? [sent(list.filter((p) => p.level === "today"), MAILED.morning)] : [])])
  }
}

export interface Watched { id: string; title: string; note: string; open: number; rows: { name: string; seen: number | null; note: string; ok: boolean }[] }
export interface ProblemsView { now: number; at: number; open: Problem[]; fixed: Problem[]; watched: Watched[] }

const say = (u: Usage | undefined) => [["Processor", u?.cpu], ["memory", u?.memory], ...Object.entries(u?.disks ?? {}).map(([m, p]) => [m === "/" ? "disk" : `disk ${m}`, p])].filter(([, p]) => p !== undefined).map(([n, p]) => `${n} ${p}%`).join(", ")

/** The page: what is open, what was fixed since yesterday, and every source with when it was last heard. */
export async function viewProblems(env: Env, cat: Catalog, at: number, now: number): Promise<ProblemsView> {
  const db = env.DB
  const [src, opened, , fixed, states, last] = await db.batch<Record<string, unknown>>([...readHub(db),
    db.prepare("SELECT * FROM problems WHERE ended >= ? AND shown = 1 ORDER BY ended DESC LIMIT 100").bind(now - 86_400_000),
    db.prepare("SELECT unit, state, since FROM unit_state"),
    db.prepare("SELECT v.value AS vantage, (SELECT MAX(ts) FROM reports WHERE vantage = v.value) AS ts FROM json_each(?) AS v").bind(JSON.stringify(cat.vantages)),
  ])
  const decided: Decided = new Map((states.results as { unit: string; state: Unit["state"]; since: number }[]).map((r) => [r.unit, r]))
  const heard = new Map((last.results as { vantage: string; ts: number | null }[]).filter((r) => r.ts !== null).map((r) => [r.vantage, r.ts!]))
  const rows = new Map((src.results as unknown as SourceRow[]).map((r) => [r.id, r])), all = units(cat, decided)
  const open = (opened.results as unknown as Problem[]).filter((p) => p.shown), rank = { now: 0, today: 1, later: 2 }
  open.sort((a, b) => rank[a.level] - rank[b.level] || a.since - b.since)
  const count = (...sources: string[]) => open.filter((p) => sources.some((s) => p.source === s || p.source.startsWith(`${s}:`))).length
  const fine = (n: number, ok: string) => (n ? `${n} open` : ok)
  const summary = rows.get("nodes"), nodes = parse<Partial<NodesState>>(summary?.state).machines ?? []
  const machines = [
    ...Object.keys(HOSTS).filter((h) => rows.has(h)).map((h) => { const r = rows.get(h)!; return { name: HOSTS[h].name, seen: r.seen, note: say(parse<HostState>(r.state).usage), ok: now - r.seen <= SILENT.machine && !open.some((p) => p.source === h && !p.key.includes("backup")) } }),
    ...nodes.map((m) => ({ name: m.name, seen: m.seen, note: say(m.usage), ok: now - m.seen <= SILENT.machine && !open.some((p) => p.source === `machine:${m.id}` || m.nodes.some((n) => p.key.endsWith(`:${n}`))) })),
  ]
  const site = [...new Set(all.filter((u) => !u.device).map((u) => u.component))].map((c) => { const mine = all.filter((u) => u.component === c), bad = mine.filter((u) => u.state !== "operational" && u.state !== "new"); return { name: mine[0].component_name, seen: heard.get(cat.vantages[0]) ?? null, note: bad.length ? `${bad.length} of ${mine.length} not fine` : `${mine.length} checked`, ok: bad.length === 0 } })
  const github = parse<GitHubState>(rows.get("github")?.state), backup = parse<HostState>(rows.get("db")?.state).backup, deploy = parse<DeployState>(rows.get("deploy")?.state)
  const one = (id: string, title: string, note: string, n: number, list: Watched["rows"]): Watched => ({ id, title, note, open: n, rows: list })
  const watched = [
    one("machines", "Our servers", machines.length ? `${machines.filter((m) => m.ok).length} of ${machines.length} fine` : "None reports yet", machines.filter((m) => !m.ok).length, machines),
    one("site", "Site and sign-in checks", fine(count("site"), "All fine"), count("site"), site),
    ...(rows.has("github") ? [one("github", "Tests and GitHub issues", fine(count("github"), "All fine"), count("github"), [{ name: "GitHub", seen: rows.get("github")!.seen, note: `${Object.keys(github.runs ?? {}).length} workflows known`, ok: count("github") === 0 }])] : []),
    ...(rows.has("errors") ? [one("errors", "Errors and crashes", fine(count("errors"), "Nothing new"), count("errors"), [{ name: "Error tracking", seen: rows.get("errors")!.seen, note: `${Object.keys(parse<ErrorsState>(rows.get("errors")!.state).issues ?? {}).length} seen today`, ok: count("errors") === 0 }])] : []),
    ...(rows.has("db") ? [(() => { const n = open.filter((p) => p.key.includes("backup")).length; return one("backups", "Backups", n ? `${n} open` : backup ? "All fine" : "No report yet", n || (backup ? 0 : 1), [{ name: "Last backup", seen: backup?.last ?? null, note: "", ok: n === 0 && !!backup }, { name: "Last check", seen: backup?.at ?? null, note: "", ok: !!backup && now - backup.at <= SILENT.backup }]) })()] : []),
    ...(hostKeys(env).deploy ? [one("releases", "Releases", fine(count("deploy"), deploy.result ? "Last one went fine" : "None reported yet"), count("deploy"), [{ name: deploy.what || "Last release", seen: deploy.at ?? null, note: "", ok: count("deploy") === 0 }])] : []),
    ...cat.vantages.slice(1).map((d) => one(`probe-${d}`, `Probe ${d}`, fine(count(`probe:${d}`, `device:${d}`), "All fine"), count(`probe:${d}`, `device:${d}`), [{ name: "Last report", seen: heard.get(d) ?? null, note: "", ok: now - (heard.get(d) ?? 0) <= SILENT.device }])),
  ]
  return { now, at, open, fixed: fixed.results as unknown as Problem[], watched }
}

/** Stop mailing one open problem until it is over (the page still shows it). */
export async function muteProblem(db: D1Database, seq: number, muted: boolean): Promise<boolean> {
  return (await db.prepare("UPDATE problems SET muted = ? WHERE seq = ? AND ended IS NULL").bind(muted ? 1 : 0, seq).run()).meta.changes > 0
}
