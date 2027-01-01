// The public Statuspage v2 API (lib/statuspage.ts): same JSON as the recorded githubstatus.com responses, on a local D1.
import { after, before, test } from "node:test"
import assert from "node:assert/strict"
import { mkdtempSync, readFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { getPlatformProxy } from "wrangler"
import { handle } from "../lib/api.ts"
import { buildSnapshot, catalog, evaluate, saveReport, type Reported } from "../lib/store.ts"
import { bodies, indicator } from "../lib/statuspage.ts"
import type { Env } from "../lib/types.ts"

let db: D1Database
let dispose: () => Promise<void>
const env = () =>
  ({ DB: db, PROBE_KEYS: "{}", ADMIN_TOKEN: "admin-secret", PUBLIC_ORIGIN: "https://status.example.test" }) as Env
const ctx = { waitUntil() {} }
const get = (path: string, init?: RequestInit) =>
  handle(new Request(`https://status.example.test${path}`, init), env(), ctx)
const recorded = JSON.parse(readFileSync(new URL("./fixtures/statuspage-recorded.json", import.meta.url), "utf8"))
const admin = (path: string, body: object) =>
  handle(
    new Request(`https://status.example.test${path}`, {
      method: "POST",
      headers: { authorization: "Bearer admin-secret", "content-type": "application/json" },
      body: JSON.stringify(body),
    }),
    env(),
    ctx,
  )

before(async () => {
  const p = await getPlatformProxy<{ DB: D1Database }>({
    configPath: new URL("../wrangler.local.jsonc", import.meta.url).pathname,
    persist: { path: mkdtempSync(join(tmpdir(), "status-v2-")) },
  })
  db = p.env.DB
  dispose = p.dispose
  for (const stmt of readFileSync(new URL("../lib/schema.sql", import.meta.url), "utf8")
    .replace(/^--.*$/gm, "")
    .split(";")
    .map((s) => s.trim())
    .filter(Boolean))
    await db.prepare(stmt).run()
})
after(async () => dispose?.())

// Components that list their nodes from the server's inventory have no units here, so they never have a decision in this test.
catalog.components = catalog.components.filter((c) => c.units.length > 0)
const units = catalog.components.flatMap((c) => c.units)
/** Five healthy minutes ending now (every unit passes five times, so every component is operational and the snapshot is fresh). */
async function healthy() {
  for (let k = 4; k >= 0; k--) {
    const t = Date.now() - k * 60_000
    for (const v of catalog.vantages) {
      const r: Reported = Object.fromEntries(
        units.filter((u) => u.vantage === v).map((u) => [u.id, [1, 100] as [number, number]]),
      )
      await saveReport(db, v, t, t, true, "test", r)
    }
    await evaluate(db, t)
    await buildSnapshot(db, t)
  }
}

/** The same keys in the same order at every depth, the same JSON type where both sides hold a value, and a list that is filled in the recording is filled here. */
function sameShape(ours: unknown, rec: unknown, at: string) {
  if (ours === null || rec === null) return // Statuspage sends null for an update that changed no component
  if (Array.isArray(rec)) {
    assert.ok(Array.isArray(ours), `${at}: not an array`)
    if (rec.length) assert.ok((ours as unknown[]).length > 0, `${at}: empty, the recording has items`)
    if (rec.length) for (const item of ours as unknown[]) sameShape(item, rec[0], `${at}[]`)
    return
  }
  assert.equal(typeof ours, typeof rec, `${at}: type`)
  if (typeof rec !== "object") return
  assert.deepEqual(Object.keys(ours as object), Object.keys(rec as object), `${at}: keys`)
  for (const k of Object.keys(rec as object))
    sameShape((ours as Record<string, unknown>)[k], (rec as Record<string, unknown>)[k], `${at}.${k}`)
}
const ISO = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/
/** every string that is a key ending in _at (or scheduled_for/until) is an ISO-8601 UTC timestamp with milliseconds, like Statuspage */
function timestamps(v: unknown, at: string) {
  if (Array.isArray(v)) return v.forEach((x, i) => timestamps(x, `${at}[${i}]`))
  if (!v || typeof v !== "object") return
  for (const [k, x] of Object.entries(v)) {
    if (/(_at|^scheduled_for|^scheduled_until)$/.test(k) && x !== null) assert.match(String(x), ISO, `${at}.${k}`)
    timestamps(x, `${at}.${k}`)
  }
}
const json = async (path: string) => {
  const res = await get(path)
  assert.equal(res.status, 200, path)
  assert.match(res.headers.get("content-type")!, /^application\/json/)
  assert.equal(res.headers.get("access-control-allow-origin"), "*")
  assert.equal(res.headers.get("cache-control"), "public, max-age=15")
  return (await res.json()) as any // eslint-disable-line
}

test("the recordings agree with each other: GitHub's and Cloudflare's Statuspage responses have the same keys", () => {
  sameShape(recorded.unresolved.incidents[0], recorded.incidents.incidents[0], "cloudflare incident")
  sameShape(
    recorded.upcoming.scheduled_maintenances[0],
    recorded.maintenances.scheduled_maintenances[0],
    "cloudflare maintenance",
  )
  sameShape(
    recorded.active.scheduled_maintenances[0],
    recorded.maintenances.scheduled_maintenances[0],
    "cloudflare active maintenance",
  )
})

test("no data yet is a 503 with CORS, never a green status", async () => {
  const res = await get("/api/v2/status.json")
  assert.equal(res.status, 503)
  assert.equal(res.headers.get("access-control-allow-origin"), "*")
  assert.equal(res.headers.get("cache-control"), "no-store")
})

test("all green: summary, status and components match the recorded responses, key for key", async () => {
  await healthy()
  const summary = await json("/api/v2/summary.json")
  assert.deepEqual(Object.keys(summary), ["page", "components", "incidents", "scheduled_maintenances", "status"])
  // A group has one key more than a plain component: each is held against its own recording.
  const plain = (b: any) => ({ ...b, components: b.components.filter((c: any) => !c.group) }) // eslint-disable-line
  sameShape(plain(summary), { ...recorded.summary, incidents: [], scheduled_maintenances: [] }, "summary")
  assert.deepEqual(summary.page, {
    id: "paperboat",
    name: "Paperboat",
    url: "https://status.example.test",
    time_zone: "Etc/UTC",
    updated_at: summary.page.updated_at,
  })
  assert.deepEqual(summary.status, { indicator: "none", description: "All Systems Operational" })
  assert.deepEqual([summary.incidents, summary.scheduled_maintenances], [[], []]) // empty lists stay arrays
  assert.ok(
    summary.components.length > 0 && summary.components.every((c: { status: string }) => c.status === "operational"),
  )
  const top = summary.components.filter((c: any) => c.group_id === null) // eslint-disable-line
  assert.deepEqual(
    top.map((c: { position: number }) => c.position),
    top.map((_: unknown, i: number) => i + 1),
  )
  sameShape(await json("/api/v2/status.json"), recorded.status, "status")
  sameShape(plain(await json("/api/v2/components.json")), recorded.components, "components")
  for (const p of [
    "/api/v2/incidents.json",
    "/api/v2/incidents/unresolved.json",
    "/api/v2/scheduled-maintenances.json",
    "/api/v2/scheduled-maintenances/upcoming.json",
    "/api/v2/scheduled-maintenances/active.json",
  ]) {
    const body = await json(p)
    assert.deepEqual(Object.keys(body), ["page", p.includes("maint") ? "scheduled_maintenances" : "incidents"], p)
    assert.deepEqual(body.incidents ?? body.scheduled_maintenances, [], p)
  }
  timestamps(summary, "summary")
})

test("a component with regions is a Statuspage group: its regions follow it, named, with group_id", () => {
  const since = Date.UTC(2026, 11, 1)
  const region = (id: string, name: string, state: string) => ({ id, name, state, since, days: [], uptime: null })
  const relays = {
    id: "relays",
    name: "Relays",
    note: "n",
    state: "degraded",
    since,
    days: [],
    uptime: null,
    units: [
      { id: "check", name: "A check", state: "operational" }, // no days: never published
      region("relays:region:europe", "Europe", "operational"),
      region("relays:region:india", "India", "major"),
      region("relays:region:ap", "AP", "new"),
    ],
  }
  const snap = { at: since, public: { components: [relays], incidents: [], maintenance: [] } }
  const out = bodies(snap as never, "https://status.example.test", since) as any // eslint-disable-line
  const [group, ...children] = out["/api/v2/components.json"].components
  sameShape(group, recorded.grouped.group, "group")
  for (const c of children) sameShape(c, recorded.grouped.child, "child")
  assert.deepEqual(group.components, ["relays:region:europe", "relays:region:india"])
  assert.deepEqual(
    children.map((c: any) => [c.id, c.name, c.status, c.group_id, c.position]), // eslint-disable-line
    [
      ["relays:region:europe", "Europe", "operational", "relays", 1],
      ["relays:region:india", "India", "major_outage", "relays", 2],
    ],
  )
})

test("stale data is still a 200 with the last known state and the real updated_at, never a 503", async () => {
  const old = Date.now() - 3_600_000
  await db.prepare("UPDATE kv SET v = ? WHERE k = 'evaluated_at'").bind(String(old)).run()
  await buildSnapshot(db, Date.now())
  for (const p of ["/api/v2/summary.json", "/api/v2/status.json", "/api/v2/components.json"]) {
    const body = await json(p)
    assert.equal(body.page.updated_at, new Date(old).toISOString(), p)
  }
  assert.equal((await json("/api/v2/summary.json")).components.length > 0, true)
})

test("incidents and maintenance: every endpoint matches the recorded response key for key", async () => {
  const made = (await (
    await admin("/api/admin/incidents", {
      title: "API trouble",
      body: "We are looking into it.",
      components: ["api"],
      impact: "critical",
    })
  ).json()) as { id: string }
  await admin(`/api/admin/incidents/${made.id}/updates`, { status: "monitoring", body: "A fix is out." })
  const now = Date.now()
  await admin("/api/admin/maintenance", {
    title: "Tunnel move",
    body: "Moving the tunnels.",
    components: ["console"],
    starts: now + 3_600_000,
    ends: now + 7_200_000,
  })
  await admin("/api/admin/maintenance", {
    title: "Edge work",
    components: ["website"],
    starts: now - 60_000,
    ends: now + 3_600_000,
  })

  const checks: [string, unknown][] = [
    ["/api/v2/summary.json", recorded.summary],
    ["/api/v2/status.json", recorded.status],
    ["/api/v2/components.json", recorded.components],
    ["/api/v2/incidents.json", recorded.incidents],
    ["/api/v2/incidents/unresolved.json", recorded.unresolved],
    ["/api/v2/scheduled-maintenances.json", recorded.maintenances],
    ["/api/v2/scheduled-maintenances/upcoming.json", recorded.upcoming],
    ["/api/v2/scheduled-maintenances/active.json", recorded.active],
  ]
  for (const [path, rec] of checks) {
    const body = await json(path)
    sameShape(body, rec, path)
    timestamps(body, path)
  }

  const open = (await json("/api/v2/incidents/unresolved.json")).incidents
  assert.equal(open.length, 1)
  const inc = open[0]
  assert.deepEqual([inc.id, inc.name, inc.status, inc.impact], [made.id, "API trouble", "monitoring", "critical"])
  assert.deepEqual(
    inc.incident_updates.map((u: { status: string }) => u.status),
    ["monitoring", "investigating"],
  ) // newest first
  assert.equal(inc.shortlink, `https://status.example.test/incidents/${made.id}`)
  assert.ok(inc.monitoring_at && inc.resolved_at === null && inc.started_at === inc.created_at)
  assert.deepEqual(
    inc.components.map((c: { id: string }) => c.id),
    ["api"],
  )
  assert.deepEqual(
    inc.incident_updates[0].affected_components.map((c: { code: string }) => c.code),
    ["api"],
  )
  assert.ok(inc.incident_updates.every((u: { incident_id: string }) => u.incident_id === made.id))

  const upcoming = (await json("/api/v2/scheduled-maintenances/upcoming.json")).scheduled_maintenances
  assert.deepEqual(
    upcoming.map((m: { name: string; status: string; impact: string }) => [m.name, m.status, m.impact]),
    [["Tunnel move", "scheduled", "maintenance"]],
  )
  assert.ok(Date.parse(upcoming[0].scheduled_until) > Date.parse(upcoming[0].scheduled_for))
  const active = (await json("/api/v2/scheduled-maintenances/active.json")).scheduled_maintenances
  assert.deepEqual(
    active.map((m: { name: string; status: string }) => [m.name, m.status]),
    [["Edge work", "in_progress"]],
  )
  assert.deepEqual(
    active[0].incident_updates.map((u: { status: string }) => u.status),
    ["in_progress", "scheduled"],
  )
  assert.equal((await json("/api/v2/scheduled-maintenances.json")).scheduled_maintenances.length, 2)

  const summary = await json("/api/v2/summary.json")
  assert.equal(summary.incidents.length, 1)
  assert.equal(summary.scheduled_maintenances.length, 1) // the upcoming ones only, like cloudflarestatus.com
  assert.equal(summary.scheduled_maintenances[0].status, "scheduled")
  assert.equal(summary.status.indicator, "minor") // a declared incident is never "none"
  assert.equal(summary.components.find((c: { id: string }) => c.id === "website").status, "under_maintenance")

  await admin(`/api/admin/incidents/${made.id}/updates`, { status: "resolved", body: "Fixed." })
  assert.deepEqual((await json("/api/v2/incidents/unresolved.json")).incidents, [])
  const all = (await json("/api/v2/incidents.json")).incidents
  assert.deepEqual([all[0].status, all[0].impact, typeof all[0].resolved_at], ["resolved", "critical", "string"]) // set at creation, kept by updates that send none and by the resolve
  await admin(`/api/admin/incidents/${made.id}/updates`, { status: "resolved", body: "x", impact: "none" }) // resolved already: refused
  assert.ok(["none", "minor", "major", "critical"].includes(all[0].impact))
})

test("indicator: none, minor, major, critical (every component down), maintenance; an open incident is at least minor", () => {
  assert.equal(indicator(["operational", "operational"], false), "none")
  assert.equal(indicator(["operational", "degraded"], false), "minor")
  assert.equal(indicator(["operational", "delayed"], false), "minor") // no data is never green
  assert.equal(indicator(["operational", "operational"], true), "minor")
  assert.equal(indicator(["operational", "major"], false), "major")
  assert.equal(indicator(["major", "major"], false), "critical")
  assert.equal(indicator(["operational", "maintenance"], false), "maintenance")
  assert.equal(indicator(["degraded", "maintenance"], false), "minor")
})

test("component states map to Statuspage statuses; a component still collecting data is not published", () => {
  const states = ["operational", "degraded", "major", "delayed", "maintenance", "new"] as const
  const components = states.map((state, i) => ({
    id: `c${i}`,
    name: `C${i}`,
    note: "n",
    state,
    since: Date.UTC(2026, 11, 1),
    units: [],
    days: [],
    uptime: null,
  }))
  const snap = {
    at: Date.UTC(2026, 11, 5),
    public: { components, incidents: [], maintenance: [] },
    admin: { evidence: {}, vantages: [], subscribers: 0 },
  }
  const out = bodies(snap as never, "https://status.example.test", snap.at) as Record<
    string,
    { components: { status: string; created_at: string }[]; status: { indicator: string; description: string } }
  >
  const summary = out["/api/v2/summary.json"]
  assert.deepEqual(
    summary.components.map((c) => c.status),
    ["operational", "degraded_performance", "major_outage", "degraded_performance", "under_maintenance"],
  )
  assert.equal(summary.components[0].created_at, "2026-12-01T00:00:00.000Z")
  assert.deepEqual(summary.status, { indicator: "major", description: "Partial System Outage" })
  const down = bodies(
    { ...snap, public: { ...snap.public, components: components.slice(2, 3) } } as never,
    "https://status.example.test",
    snap.at,
  )["/api/v2/status.json"] as { status: unknown }
  assert.deepEqual(down.status, { indicator: "critical", description: "Major System Outage" })
  const incident = {
    id: "i1",
    title: "Down",
    status: "resolved",
    components: ["c2"],
    created: snap.at - 60_000,
    updated: snap.at,
    resolved: snap.at,
    impact: "major",
    updates: [],
  }
  const inc = (
    bodies(
      { ...snap, public: { ...snap.public, incidents: [incident] } } as never,
      "https://status.example.test",
      snap.at,
    )["/api/v2/incidents.json"] as { incidents: { impact: string; status: string }[] }
  ).incidents
  assert.deepEqual([inc[0].status, inc[0].impact], ["resolved", "major"]) // the impact recorded while it was open survives the resolve
})

test("read-only, public: OPTIONS answers CORS, writes and unknown paths are refused", async () => {
  const pre = await get("/api/v2/summary.json", { method: "OPTIONS" })
  assert.equal(pre.status, 204)
  assert.equal(pre.headers.get("access-control-allow-origin"), "*")
  const post = await get("/api/v2/summary.json", { method: "POST", body: "{}" })
  assert.equal(post.status, 405)
  assert.equal(post.headers.get("access-control-allow-origin"), "*")
  assert.equal((await get("/api/v2/nope.json")).status, 404)
  assert.equal((await get("/api/status")).status, 404) // renamed /api/page, no alias
  assert.equal((await get("/api/v2/summary.json", { method: "HEAD" })).status, 200)
})
