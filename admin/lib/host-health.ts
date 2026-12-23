import type { Data } from "@/lib/api"

export type Level = "normal" | "warning" | "critical"
export type HostResource = { percent: number; level: Level }
export type HostsPayload = { hosts: Record<string, { resources: Record<string, HostResource>; unreachable: boolean }>; stale_after_seconds: number }
export type PortsPayload = { pools: Record<string, HostResource> }
export type CanaryStep = { step: string; ok: boolean; error: string }
export type CanaryRun = { started: string; finished: string; ok: boolean; steps: CanaryStep[] }
export type DeployPayload = { rolled_back: boolean; kept_migrated: boolean; what: string; reason?: string; deploy_failed?: boolean; green_after?: boolean; rollback_ok?: boolean; at?: string }
export type CanaryPayload = { red: boolean; red_since: string | null; failing: Record<string, number>; last: CanaryRun | null; account_last: CanaryRun | null; stale_after_seconds: number }

export type Reports = Data<"/v1/admin/host-health">["reports"]
export type Alert = { id: string; level: "warning" | "critical"; title: string; body: string; since?: string }

const MAX_KEYS = 100
/** An object's own entries, bounded, without "__proto__" (JSON.parse makes it an own key; assigning it would change a prototype). */
const rec = (v: unknown): Record<string, unknown> =>
  v && typeof v === "object" && !Array.isArray(v) ? Object.fromEntries(Object.entries(v).filter(([k]) => k !== "__proto__").slice(0, MAX_KEYS).map(([k, x]) => [k.slice(0, 100), x])) : {}
const text = (v: unknown, max = 300) => (typeof v === "string" ? v.slice(0, max) : "")
const when = (v: unknown) => (typeof v === "string" && Number.isFinite(Date.parse(v)) ? v : undefined)
const LEVELS = ["normal", "warning", "critical"]

function resourceLevels(v: unknown): Record<string, HostResource> {
  const resources: Record<string, HostResource> = {}
  for (const [key, r] of Object.entries(rec(v))) {
    const x = rec(r)
    if (typeof x.percent === "number" && Number.isFinite(x.percent) && LEVELS.includes(x.level as string)) resources[key] = { percent: Math.min(100, Math.max(0, x.percent)), level: x.level as Level }
  }
  return resources
}

function hostsPayload(p: Record<string, unknown>): HostsPayload {
  const hosts: HostsPayload["hosts"] = {}
  for (const [name, raw] of Object.entries(rec(p.hosts))) {
    const h = rec(raw)
    hosts[name] = { resources: resourceLevels(h.resources), unreachable: h.unreachable === true }
  }
  return { hosts, stale_after_seconds: staleAfter(p) }
}

const staleAfter = (p: Record<string, unknown>) => (typeof p.stale_after_seconds === "number" && p.stale_after_seconds > 0 ? p.stale_after_seconds : 300)

function run(v: unknown): CanaryRun | null {
  if (!v || typeof v !== "object") return null
  const r = rec(v)
  const steps = (Array.isArray(r.steps) ? r.steps : []).map(rec).map((x) => ({ step: text(x.step), ok: x.ok === true, error: text(x.error, 200) }))
  return { started: when(r.started) ?? "", finished: when(r.finished) ?? "", ok: r.ok === true, steps }
}

function canaryPayload(p: Record<string, unknown>): CanaryPayload {
  const failing: Record<string, number> = {}
  for (const [step, n] of Object.entries(rec(p.failing))) if (typeof n === "number" && Number.isFinite(n)) failing[step] = n
  return { red: p.red === true, red_since: when(p.red_since) ?? null, failing, last: run(p.last), account_last: run(p.account_last), stale_after_seconds: staleAfter(p) }
}

function deployPayload(p: Record<string, unknown>): DeployPayload {
  const flag = (v: unknown) => (typeof v === "boolean" ? v : undefined)
  return { rolled_back: p.rolled_back === true, kept_migrated: p.kept_migrated === true, what: text(p.what), reason: text(p.reason) || undefined, deploy_failed: flag(p.deploy_failed),
    green_after: flag(p.green_after), rollback_ok: flag(p.rollback_ok), at: when(p.at) }
}

const NORMALIZE = { hosts: hostsPayload, canary: canaryPayload, deploy: deployPayload, ports: (p: Record<string, unknown>): PortsPayload => ({ pools: resourceLevels(p.pools) }) } as const

/** The report of one source, typed. The server stores whatever the reporter sent (one token writes all three sources), so the payload is
 *  rebuilt field by field: anything that is not the expected shape is dropped or defaulted, and nothing a reporter sends can throw in the panel. */
export function pick<S extends keyof typeof NORMALIZE>(reports: Reports | undefined, source: S): { payload: ReturnType<(typeof NORMALIZE)[S]>; reported_at: string } | undefined {
  const found = reports?.find((r) => r.source === source)
  if (!found || !found.payload || typeof found.payload !== "object" || Array.isArray(found.payload)) return undefined
  const reported_at = when(found.reported_at)
  return reported_at ? { payload: NORMALIZE[source](found.payload as Record<string, unknown>) as ReturnType<(typeof NORMALIZE)[S]>, reported_at } : undefined
}

/** The reporter says how often it reports; a report older than five of its intervals means the sampler or the canary stopped. */
export function isStale(report: { reported_at: string; payload: { stale_after_seconds?: number } }, now: number): boolean {
  return now - Date.parse(report.reported_at) > (report.payload.stale_after_seconds ?? 300) * 1000
}

/** Everything the panel should call an open alert right now: resources over their thresholds, unsampleable hosts, failing canary steps, silent reporters. */
export function openAlerts(reports: Reports | undefined, now: number): Alert[] {
  const alerts: Alert[] = []
  const hosts = pick(reports, "hosts")
  const canary = pick(reports, "canary")
  if (hosts && isStale(hosts, now)) alerts.push({ id: "hosts-stale", level: "critical", title: "Host capacity is not reported", body: "The production sampler stopped reporting.", since: hosts.reported_at })
  for (const [host, h] of Object.entries(hosts?.payload.hosts ?? {})) {
    if (h.unreachable) alerts.push({ id: `unreachable:${host}`, level: "critical", title: `${host} cannot be sampled`, body: "Its capacity is unknown." })
    for (const [name, r] of Object.entries(h.resources)) {
      if (r.level !== "normal") alerts.push({ id: `${host}:${name}`, level: r.level, title: `${host} ${name} ${r.level}`, body: `${name} is at ${r.percent}% of this host's capacity.` })
    }
  }
  for (const [pool, r] of Object.entries(pick(reports, "ports")?.payload.pools ?? {}))
    if (r.level !== "normal") alerts.push({ id: `ports:${pool}`, level: r.level, title: `Public port numbers ${r.level} (${pool})`, body: `${r.percent}% of this pool's TCP and UDP port numbers are in use. When it is full, no new TCP or UDP tunnel can start on our edges.` })
  if (canary && isStale(canary, now)) alerts.push({ id: "canary-stale", level: "critical", title: "The production canary is not reporting", body: "No canary result has arrived.", since: canary.reported_at })
  if (canary?.payload.red) {
    for (const [step, runs] of Object.entries(canary.payload.failing)) {
      const error = [canary.payload.last, canary.payload.account_last].flatMap((run) => run?.steps ?? []).find((s) => s.step === step && !s.ok)?.error
      alerts.push({ id: `canary:${step}`, level: "critical", title: `Canary step ${step} is failing`, body: `Failed ${runs} runs in a row${error ? `: ${error}` : ""}.`, since: canary.payload.red_since ?? undefined })
    }
  }
  const deploy = pick(reports, "deploy")?.payload
  if (deploy?.rolled_back === true) {
    const cause = deploy.deploy_failed === true ? "its deploy command failed" : `it failed its canary check (${deploy.reason ?? "no reason recorded"})`
    const after = deploy.rollback_ok === false ? "A rollback step failed, so some servers or edges may still run the new version: check the deploy log and finish the rollback by hand."
      : deploy.green_after === true ? "The previous server and edges are serving again and the canary is green."
      : deploy.green_after === false ? "The previous server and edges are serving again, but the canary is still red: check the canary alerts."
      : "The previous server and edges are serving again; the canary result is not in yet."
    alerts.push({ id: "deploy:rolled-back", level: "critical", title: "A deploy was rolled back automatically", body: `${deploy.what} was rolled back because ${cause}. ${after} Fix the cause and deploy again; this clears when a deploy stays.`, since: deploy.at })
  }
  if (deploy?.kept_migrated === true)
    alerts.push({ id: "deploy:kept-migrated", level: "critical", title: "A failed deploy could not be rolled back", body: `${deploy.what} failed its canary check, but its database migrations have no passing compatibility check with the previous server, so the new server keeps serving. Deploy a fix forward.`, since: deploy.at })
  return alerts.sort((a, b) => Number(b.level === "critical") - Number(a.level === "critical"))
}
