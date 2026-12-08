// Integration: the real Worker code on a local D1 (wrangler's getPlatformProxy), time driven by hand.
import { after, before, test } from "node:test"
import assert from "node:assert/strict"
import { mkdtempSync, readFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { getPlatformProxy } from "wrangler"
import { handle, incidentPage } from "../lib/api.ts"
import { BACKOFF_MS, MAX_ABANDONED, deliverDue, validUrl } from "../lib/webhook.ts"
import { tick } from "../lib/tick.ts"
import { sign, verifyProbe } from "../lib/probe.ts"
import { admitProbe, buildSnapshot, catalog, evaluate, loadCatalog, minute, readSnapshot, saveReport, type Reported } from "../lib/store.ts"
import { parseNodes, refreshNodes, withNodes } from "../lib/nodes.ts"
import { uptimeBar, uptimePercent } from "../lib/uptime.ts"
import { overall, type Payload } from "../src/scripts/model.ts"
import type { Env, StatusNode } from "../lib/types.ts"

let db: D1Database
let dispose: () => Promise<void>
const env = () => ({ DB: db, PROBE_KEYS: JSON.stringify({ "vantage-b": "k-anvit", "region:eu-1": "k-eu", "region:us-west-1": "k-us" }), ADMIN_TOKEN: "admin-secret" }) as Env
const ctx = { waitUntil() {} }
const call = (request: unknown, e: Env, c = ctx) => handle(request as Request, e, c)
const T0 = minute(Date.UTC(2026, 10, 18, 12, 0, 0))

before(async () => {
  const p = await getPlatformProxy<{ DB: D1Database }>({ configPath: new URL("../dev/wrangler.jsonc", import.meta.url).pathname, persist: { path: mkdtempSync(join(tmpdir(), "status-")) } })
  db = p.env.DB
  dispose = p.dispose
  for (const stmt of readFileSync(new URL("../schema.sql", import.meta.url), "utf8").replace(/^--.*$/gm, "").split(";").map((s) => s.trim()).filter(Boolean)) await db.prepare(stmt).run()
  await setNodes(NODES)
})
after(async () => dispose?.())

const node = (id: string, role: StatusNode["role"], region_name: string, site = ""): StatusNode => ({ id, role, region: id, region_name, site, host: `${id}.node.example.test`, tcp_port: 443 })
const NODES = [node("eu-1", "relay", "Frankfurt"), node("us-west-1", "relay", "Oregon", "pdx"), node("eu-1", "edge", "Frankfurt"), node("us-west-1", "edge", "Oregon", "pdx")]
let allUnits = catalog.components.flatMap((c) => c.units)
/** The server's managed node inventory as the Worker last stored it (lib/nodes.ts refreshNodes), and the units that follow from it. */
async function setNodes(nodes: StatusNode[]) {
  await db.prepare("INSERT INTO kv (k, v) VALUES ('nodes', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v").bind(JSON.stringify(nodes)).run()
  allUnits = (await loadCatalog(db)).components.flatMap((c) => c.units)
}
/** every unit healthy except `bad` */
const report = (vantage: string, bad: string[] = [], ms = 100): Reported =>
  Object.fromEntries(allUnits.filter((u) => u.vantages.includes(vantage)).map((u) => [u.id, [bad.includes(u.id) ? 0 : 1, ms] as [number, number]]))
async function minuteOf(i: number, badBy: Record<string, string[]> = {}, silent: string[] = []) {
  const now = T0 + i * 60_000 + 5_000
  for (const v of (await loadCatalog(db)).vantages) if (!silent.includes(v)) await saveReport(db, v, now, now, true, "test", report(v, badBy[v] ?? []))
  await evaluate(db, now)
  return (await buildSnapshot(db, now)).public.components
}
const state = (cs: Awaited<ReturnType<typeof minuteOf>>, id: string) => cs.find((c) => c.id === id)!.state

test("healthy for five minutes is operational everywhere", async () => {
  let cs: Awaited<ReturnType<typeof minuteOf>> = []
  for (let i = 0; i < 5; i++) cs = await minuteOf(i)
  assert.ok(cs.every((c) => c.state === "operational"), JSON.stringify(cs.map((c) => [c.id, c.state])))
})

test("one relay down on two vantages for three minutes: only the relays component, degraded (the other relay is fine); then recovery after five passes", async () => {
  const bad = { "region:us-west-1": ["relay:eu-1"], "vantage-b": ["relay:eu-1"] } // the two probe hosts outside eu-1's region
  let cs = await minuteOf(5, bad)
  cs = await minuteOf(6, bad)
  assert.equal(state(cs, "relays"), "operational") // two failures are not enough
  cs = await minuteOf(7, bad)
  assert.equal(state(cs, "relays"), "degraded")
  assert.equal(state(cs, "edges"), "operational")
  assert.equal(state(cs, "api"), "operational")
  for (let i = 8; i < 12; i++) cs = await minuteOf(i)
  assert.notEqual(state(cs, "relays"), "operational") // four passes: not yet
  cs = await minuteOf(12)
  assert.equal(state(cs, "relays"), "operational")
})

test("both relays down on two vantages is major; one vantage down alone is not", async () => {
  const alone = { "vantage-b": ["relay:eu-1", "relay:us-west-1"] }
  let cs = await minuteOf(13, alone)
  cs = await minuteOf(14, alone)
  cs = await minuteOf(15, alone)
  assert.equal(state(cs, "relays"), "operational")
  const both = { "vantage-b": ["relay:eu-1", "relay:us-west-1"], "region:us-west-1": ["relay:eu-1"], "region:eu-1": ["relay:us-west-1"] } // each relay: the other region and vantage-b agree
  for (let i = 16; i < 19; i++) cs = await minuteOf(i, both)
  assert.equal(state(cs, "relays"), "major")
  for (let i = 19; i < 24; i++) cs = await minuteOf(i)
  assert.equal(state(cs, "relays"), "operational")
})

test("a silent probe host (no internet, results discarded) never turns anything red or green: data goes delayed after 3 minutes", async () => {
  let cs: Awaited<ReturnType<typeof minuteOf>> = []
  for (let i = 24; i < 30; i++) cs = await minuteOf(i, {}, ["vantage-b", "cloudflare", "region:eu-1", "region:us-west-1"])
  assert.ok(cs.every((c) => c.state === "delayed"))
  const stored = await db.prepare("SELECT COUNT(*) AS n FROM reports WHERE bucket >= ?").bind(T0 + 24 * 60_000).first<{ n: number }>()
  assert.equal(stored!.n, 0)
})

test("a vantage whose own internet is down sends a heartbeat but its results are discarded", async () => {
  const now = T0 + 40 * 60_000
  await saveReport(db, "vantage-b", now, now, false, "test", report("vantage-b", ["api_health"]))
  const row = await db.prepare("SELECT net_ok, results FROM reports WHERE vantage = 'vantage-b' AND bucket = ?").bind(minute(now)).first<{ net_ok: number; results: string }>()
  assert.deepEqual(row, { net_ok: 0, results: "{}" })
})

async function signed(vantage: string, key: string, body: object, tsOffset = 0) {
  const text = JSON.stringify({ vantage, ts: Date.now() + tsOffset, net_ok: true, results: [{ unit: "api_health", ok: true, ms: 12 }], ...body })
  const ts = JSON.parse(text).ts
  return new Request("https://status.test/api/probe", { method: "POST", body: text, headers: { "x-status-signature": await sign(key, `${vantage}\n${ts}\n${text}`) } })
}

test("probe writes need a valid signature for the vantage", async () => {
  assert.equal((await call(await signed("vantage-b", "k-anvit", {}), env(), ctx)).status, 200)
  assert.equal((await call(await signed("vantage-b", "wrong", {}), env(), ctx)).status, 401)
  assert.equal((await call(await signed("vantage-b", "k-eu", {}), env(), ctx)).status, 401) // another host's key
  assert.equal((await call(await signed("vantage-b", "k-anvit", {}, -600_000), env(), ctx)).status, 401) // replayed
  assert.equal((await call(await signed("cloudflare", "k-anvit", {}), env(), ctx)).status, 401) // the Worker's own vantage cannot be written from outside
  assert.equal((await call(await signed("vantage-z", "k-oracle", {}), env(), ctx)).status, 401) // not a declared vantage: refused even with a key
  const body = await signed("vantage-b", "k-anvit", {})
  const tampered = new Request(body.url, { method: "POST", headers: body.headers, body: (await body.text()).replace('"ok":true', '"ok":false') })
  assert.equal((await call(tampered, env(), ctx)).status, 401)
})

test("public status is delayed when the last decision is older than 3 minutes, never green", async () => {
  const stale = Date.now() - 200_000
  await saveReport(db, "vantage-b", stale, stale, true, "t", report("vantage-b"))
  await evaluate(db, stale)
  await buildSnapshot(db, Date.now())
  const res = (await (await call(new Request("https://status.test/api/page"), env())).json()) as { delayed: boolean }
  assert.equal(res.delayed, true)
  await evaluate(db, Date.now())
  await buildSnapshot(db, Date.now())
  const fresh = (await (await call(new Request("https://status.test/api/page"), env())).json()) as { delayed: boolean }
  assert.equal(fresh.delayed, false)
})

const admin = (path: string, body?: object, token = "admin-secret") =>
  call(new Request(`https://status.test${path}`, { method: body ? "POST" : "GET", headers: { authorization: `Bearer ${token}`, "content-type": "application/json" }, body: body && JSON.stringify(body) }), env(), ctx)

test("incidents: admin only, human text, updates, resolve, feed", async () => {
  assert.equal((await admin("/api/admin/state", undefined, "nope")).status, 401)
  assert.equal((await admin("/api/admin/incidents", { title: "x", body: "y", components: ["nope"] })).status, 400)
  const created = (await (await admin("/api/admin/incidents", { title: "Relay trouble", body: "We are looking into it.", components: ["relays"] })).json()) as { id: string; status: string; impact: string }
  assert.equal(created.status, "investigating")
  assert.equal((await admin("/api/admin/incidents", { title: "x", body: "y", components: ["relays"], impact: "huge" })).status, 400)
  assert.equal(created.impact, "minor") // the default
  assert.equal(((await (await admin(`/api/admin/incidents/${created.id}/updates`, { status: "monitoring", body: "m", impact: "critical" })).json()) as { impact: string }).impact, "critical")
  assert.equal((await admin(`/api/admin/incidents/${created.id}/updates`, { status: "monitoring", body: "m", impact: "huge" })).status, 400)
  const upd = await admin(`/api/admin/incidents/${created.id}/updates`, { status: "resolved", body: "Fixed." })
  assert.equal(upd.status, 200)
  assert.equal((await admin(`/api/admin/incidents/${created.id}/updates`, { status: "monitoring", body: "again" })).status, 409)
  const snap = (await readSnapshot(db))!
  assert.equal(snap.public.incidents[0].status, "resolved")
  assert.equal(snap.public.incidents[0].updates.length, 3)
  const feed = await (await call(new Request("https://status.test/api/feed.xml"), { ...env(), PUBLIC_ORIGIN: "https://status.test" }, ctx)).text()
  assert.match(feed, /<title>\[resolved\] Relay trouble<\/title>/)
})

test("/incidents/<id> serves the page shell, 404 for an unknown id", async () => {
  const asked: string[] = []
  const e = { ...env(), ASSETS: { fetch: async (r: Request) => (asked.push(new URL(r.url).pathname), new Response("<shell>", { headers: { "content-type": "text/html" } })) } } as unknown as Env
  const some = (await db.prepare("SELECT id FROM incidents LIMIT 1").first<{ id: string }>())!
  const ok = await incidentPage(new Request(`https://status.test/incidents/${some.id}`), e)
  assert.deepEqual([ok.status, await ok.text(), asked], [200, "<shell>", ["/incidents/"]])
  const none = await incidentPage(new Request("https://status.test/incidents/nope"), e)
  assert.deepEqual([none.status, await none.text()], [404, "<shell>"]) // the shell says "Incident not found"
  assert.equal((await incidentPage(new Request(`https://status.test/incidents/${some.id}`, { method: "POST" }), e)).status, 405)
  assert.equal((await incidentPage(new Request(`https://status.test/incidents/${some.id}`), env())).status, 404) // no assets bound
})

test("maintenance window hides downtime from the component and is not counted", async () => {
  const now = Date.now()
  const r = await admin("/api/admin/maintenance", { title: "Relay move", components: ["relays"], starts: now - 1000, ends: now + 3_600_000 })
  assert.equal(r.status, 201)
  const snap = await buildSnapshot(db, now)
  assert.equal(snap.public.components.find((c) => c.id === "relays")!.state, "maintenance")
  assert.equal((await admin("/api/admin/maintenance", { title: "bad", components: ["relays"], starts: now, ends: now - 1 })).status, 400)
})

test("subscribe is off without mail configured and never errors the page", async () => {
  const res = await call(new Request("https://status.test/api/subscribe", { method: "POST", body: JSON.stringify({ email: "a@example.test" }) }), env(), ctx)
  assert.equal(res.status, 503)
})

test("components follow the server's node inventory: an enrolled node appears, a removed one disappears, names come from region and label", async () => {
  const names = async () => {
    const comps = (await buildSnapshot(db, T0 + 40 * 60_000)).public.components
    return Object.fromEntries(["relays", "edges"].map((id) => [id, comps.find((c) => c.id === id)!.units.map((u) => `${u.id}=${u.name}`)]))
  }
  assert.deepEqual((await names()).relays, ["relay:eu-1=Frankfurt · eu-1", "relay:us-west-1=Oregon · pdx"])
  await setNodes([...NODES, node("ap-1", "relay", "Singapore", "sin")]) // enrolled in the panel
  assert.deepEqual((await names()).relays.at(-1), "relay:ap-1=Singapore · sin")
  assert.equal((await names()).edges.length, 1 + 2) // previews + two edge nodes
  // a probe may report the new unit now, and an unknown one is dropped
  const body = JSON.stringify({ vantage: "vantage-b", ts: Date.now(), net_ok: true, build: "t", results: [{ unit: "relay:ap-1", ok: true, ms: 5 }, { unit: "relay:gone", ok: true, ms: 5 }] })
  const parsed = await verifyProbe(env(), new Request("https://status.test/api/probe", { method: "POST", headers: { "x-status-signature": await sign("k-anvit", `vantage-b\n${JSON.parse(body).ts}\n${body}`) }, body }), body, Date.now())
  assert.deepEqual(Object.keys((parsed as { results: Reported }).results), ["relay:ap-1"])
  await setNodes(NODES.filter((n) => n.id !== "us-west-1")) // removed in the panel
  await evaluate(db, T0 + 41 * 60_000)
  assert.deepEqual((await names()).relays, ["relay:eu-1=Frankfurt · eu-1"])
  assert.equal(await db.prepare("SELECT 1 AS x FROM unit_state WHERE unit = 'relay:us-west-1'").first(), null)
  await setNodes(NODES)
})

test("the Worker reads the inventory from the server; a malformed or failed answer keeps the last list", async () => {
  const good = { data: { nodes: [node("eu-1", "relay", "Frankfurt")] } }
  const real = globalThis.fetch
  const answer = (res: Response | Error) => { globalThis.fetch = (async () => { if (res instanceof Error) throw res; return res }) as typeof fetch }
  const stored = async () => JSON.parse((await db.prepare("SELECT v FROM kv WHERE k = 'nodes'").first<{ v: string }>())!.v) as StatusNode[]
  try {
    const e = { ...env(), STATUS_NODES_URL: "https://server.test/v1/operations/status/nodes", STATUS_NODES_TOKEN: "t" }
    answer(Response.json(good))
    await refreshNodes(e)
    assert.deepEqual((await stored()).map((n) => n.id), ["eu-1"])
    for (const bad of [Response.json({ data: { nodes: [{ id: "x", role: "db" }] } }), new Response("nope", { status: 503 }), new Error("offline")]) {
      answer(bad)
      await refreshNodes(e)
      assert.deepEqual((await stored()).map((n) => n.id), ["eu-1"])
    }
    assert.equal(parseNodes({ data: { nodes: [{ ...node("eu-1", "relay", "F"), tcp_port: 70000 }] } }), null)
    for (const host of ["a/b", "h?x", "u@h", " h", "-h", "10.0.0.1:80", ""]) assert.equal(parseNodes({ data: { nodes: [{ ...node("eu-1", "relay", "F"), host }] } }), null, host)
    for (const region of ["Mumbai", "mumbai ", "", "region:eu", "-eu"]) assert.equal(parseNodes({ data: { nodes: [{ ...node("eu-1", "relay", "F"), region }] } }), null, region) // a region spelled differently from the server's id would escape its own-region exclusion
    assert.equal(parseNodes({ data: { nodes: [node("eu-1", "relay", "F"), node("eu-1", "relay", "F")] } })!.length, 1) // a repeated role is one unit
  } finally {
    globalThis.fetch = real
    await setNodes(NODES)
  }
})

test("the server being down changes nothing on the page: the stored node list stays listed, is evaluated and accepts probe results", async () => {
  const real = globalThis.fetch
  const units = async () => (await buildSnapshot(db, T0 + 50 * 60_000)).public.components.flatMap((c) => c.units.map((u) => u.id))
  try {
    const before = await units()
    assert.ok(before.includes("relay:eu-1") && before.includes("edge:us-west-1"))
    globalThis.fetch = (async () => { throw new Error("server unreachable") }) as typeof fetch
    const e = { ...env(), STATUS_NODES_URL: "https://server.test/v1/operations/status/nodes", STATUS_NODES_TOKEN: "t" }
    await tick(e, T0 + 50 * 60_000) // the cron: fetch fails, the stored list is kept, every unit is still decided
    assert.deepEqual(await units(), before)
    const now = T0 + 51 * 60_000
    for (const v of ["vantage-b", "region:eu-1", "region:us-west-1"]) await saveReport(db, v, now, now, true, "test", report(v, ["relay:us-west-1"]))
    const evidence = await evaluate(db, now)
    for (const id of ["relay:eu-1", "relay:us-west-1"]) // every outside probe's results for the stored node were accepted and counted
      assert.ok(evidence[id].length === 2 && evidence[id].every((e) => e.view !== "stale"), id)
  } finally {
    globalThis.fetch = real
    await setNodes(NODES)
  }
})

test("a probe host fetches the node list with a signed request only", async () => {
  const ask = async (key: string, vantage = "vantage-b", ts = Date.now()) =>
    call(new Request("https://status.test/api/probe/nodes", { headers: { "x-status-vantage": vantage, "x-status-ts": String(ts), "x-status-signature": await sign(key, `${vantage}\n${ts}\nnodes`) } }), env())
  const ok = await ask("k-anvit")
  assert.equal(ok.status, 200)
  assert.equal(((await ok.json()) as { nodes: StatusNode[] }).nodes.length, NODES.length)
  assert.equal((await ask("wrong")).status, 401)
  assert.equal((await ask("k-anvit", "vantage-b", Date.now() - 600_000)).status, 401)
  assert.equal((await ask("k-oracle", "vantage-z")).status, 401) // not a declared vantage
  assert.equal((await ask("k-anvit", "nobody")).status, 401)
})

test("catalog: unit ids are unique and every unit's vantages are declared", async () => {
  const ids = allUnits.map((u) => u.id)
  assert.equal(new Set(ids).size, ids.length)
  const declared = (await loadCatalog(db)).vantages
  for (const u of allUnits) for (const v of u.vantages) assert.ok(declared.includes(v), `${u.id}: ${v}`)
})

// Quorum: a node is judged only from outside its own region. Regions: eu-1 and us-west-1 carry `region:<id>` probe hosts,
// india's probe host is the fixed vantage-b (config/components.ts `regions`). There is no probe outside the regions.
const QUORUM_NODES = [node("eu-1", "relay", "Frankfurt"), node("us-west-1", "relay", "Oregon"), node("india", "relay", "Mumbai")]
const QENV = env
let qi = 100
/** One minute from every probe host that is not in `silent`; `bad` lists the units each reports failing. Own-region units are never in a host's own report: `own` adds them. */
async function minuteQ(bad: Record<string, string[]> = {}, silent: string[] = [], own: Record<string, string[]> = {}) {
  const now = T0 + qi++ * 60_000 + 5_000
  for (const v of (await loadCatalog(db)).vantages) {
    if (silent.includes(v)) continue
    const r = report(v, bad[v] ?? [])
    for (const u of own[v] ?? []) r[u] = [(bad[v] ?? []).includes(u) ? 0 : 1, 100]
    await saveReport(db, v, now, now, true, "test", r)
  }
  const evidence = await evaluate(db, now)
  const snap = (await buildSnapshot(db, now)).public
  const units = Object.fromEntries(snap.components.flatMap((c) => c.units.map((u) => [u.id, u.state])))
  return { units, evidence, comps: snap.components, now }
}

test("quorum: a node's own region never judges it; vantage points outside it do", async () => {
  await setNodes(QUORUM_NODES)
  await db.prepare("DELETE FROM reports").run() // earlier tests post on the real clock; these ones run on the simulated one
  const vs = Object.fromEntries(allUnits.filter((u) => u.id.startsWith("relay:")).map((u) => [u.id, u.vantages]))
  assert.deepEqual(vs["relay:eu-1"], ["vantage-b", "region:us-west-1"]) // exactly the other two regions
  assert.deepEqual(vs["relay:us-west-1"], ["vantage-b", "region:eu-1"])
  assert.deepEqual(vs["relay:india"], ["region:eu-1", "region:us-west-1"]) // vantage-b sits in india
  assert.deepEqual(allUnits.find((u) => u.id === "api_auth")!.vantages, ["vantage-b", "region:eu-1", "region:us-west-1"]) // a fixed unit: all three node probes
  assert.ok(!(await loadCatalog(db)).vantages.includes("region:india")) // its probe host is vantage-b, not a second one
  for (let i = 0; i < 5; i++) await minuteQ()
  assert.ok(Object.values((await minuteQ()).units).every((s) => s === "operational"))
})

test("quorum: a node's own probe failing it, even on every check, never reaches the page", async () => {
  const own = { "region:eu-1": ["relay:eu-1"], "vantage-b": ["relay:india"] }
  const bad = { "region:eu-1": ["relay:eu-1"], "vantage-b": ["relay:india"] }
  let q = await minuteQ()
  for (let i = 0; i < 5; i++) q = await minuteQ(bad, [], own)
  assert.equal(q.units["relay:eu-1"], "operational")
  assert.equal(q.units["relay:india"], "operational")
  assert.ok(q.evidence["relay:eu-1"].every((e) => e.vantage !== "region:eu-1")) // not even listed as evidence
  assert.ok(q.evidence["relay:india"].every((e) => e.vantage !== "vantage-b"))
  // and the Worker accepted such a report (the same probe host feeds its canary alerts), it just is not used
  const stored = await db.prepare("SELECT results FROM reports WHERE vantage = 'region:eu-1' ORDER BY ts DESC LIMIT 1").first<{ results: string }>()
  assert.equal(JSON.parse(stored!.results)["relay:eu-1"][0], 0)
})

test("quorum: one outside region failing is not down; both is; a silent region never makes it down", async () => {
  for (let i = 0; i < 6; i++) await minuteQ() // clean slate: everything green
  let q = await minuteQ()
  for (let i = 0; i < 4; i++) q = await minuteQ({ "region:us-west-1": ["relay:eu-1"] }) // only us-west-1 sees eu-1 down
  assert.notEqual(q.units["relay:eu-1"], "major")
  for (let i = 0; i < 6; i++) q = await minuteQ()
  for (let i = 0; i < 4; i++) q = await minuteQ({ "region:us-west-1": ["relay:eu-1"], "vantage-b": ["relay:eu-1"] }) // both the other regions agree
  assert.equal(q.units["relay:eu-1"], "major")
  assert.equal(q.units["relay:us-west-1"], "operational")
  for (let i = 0; i < 6; i++) q = await minuteQ()
  assert.equal(q.units["relay:eu-1"], "operational")
  // a heartbeat gap: the second region is silent, so one failing region cannot make the node red
  for (let i = 0; i < 5; i++) q = await minuteQ({ "vantage-b": ["relay:eu-1"] }, ["region:us-west-1"])
  assert.equal(q.units["relay:eu-1"], "degraded")
  // every outside probe silent: unknown, not down
  for (let i = 0; i < 4; i++) q = await minuteQ({}, ["region:us-west-1", "vantage-b"])
  assert.equal(q.units["relay:eu-1"], "delayed")
  for (let i = 0; i < 6; i++) q = await minuteQ()
  assert.equal(q.units["relay:eu-1"], "operational")
})

test("quorum: a service that is not a node (API, sign-in, ...) is judged by the three node probes, two of three is down", async () => {
  const unit = "api_auth" // no Cloudflare vote on this one: exactly the three node probes
  for (let i = 0; i < 6; i++) await minuteQ()
  let q = await minuteQ()
  for (let i = 0; i < 4; i++) q = await minuteQ({ "region:eu-1": [unit] })
  assert.notEqual(q.units[unit], "major") // one probe alone
  for (let i = 0; i < 6; i++) q = await minuteQ()
  for (let i = 0; i < 4; i++) q = await minuteQ({ "region:eu-1": [unit], "vantage-b": [unit] })
  assert.equal(q.units[unit], "major")
  for (let i = 0; i < 6; i++) q = await minuteQ()
  assert.equal(q.units[unit], "operational")
  // one node probe is down for good (its host is gone): the other two still decide, and one failing of them is degraded at most
  for (let i = 0; i < 5; i++) q = await minuteQ({ "vantage-b": [unit] }, ["region:us-west-1"])
  assert.equal(q.units[unit], "operational") // two fresh witnesses (vantage-b fails, eu-1 passes): not confirmed
  for (let i = 0; i < 5; i++) q = await minuteQ({ "vantage-b": [unit] }, ["region:us-west-1", "region:eu-1"])
  assert.equal(q.units[unit], "degraded") // one witness left and failing: never red, never green
})

test("quorum: a node is judged by exactly the other two regions, a service by all three", () => {
  const nodes = [node("eu", "relay", "Frankfurt"), node("us", "relay", "Oregon"), node("mumbai", "relay", "Mumbai")]
  const base = { vantages: ["vantage-b", "cloudflare"], regions: { "vantage-b": "mumbai" }, components: [
    { id: "api", name: "API", note: "", units: [{ id: "api_auth", vantages: ["@regions"], slowMs: 1 }, { id: "api_health", vantages: ["@regions", "cloudflare"], slowMs: 1 }] },
    { id: "relays", name: "Relays", note: "", units: [], nodes: { role: "relay" as const, vantages: ["@regions"], slowMs: 1 } }] }
  const units = Object.fromEntries(withNodes(base, nodes).components.flatMap((c) => c.units).map((u) => [u.id, u.vantages]))
  assert.deepEqual(units["relay:eu"], ["vantage-b", "region:us"])
  assert.deepEqual(units["relay:us"], ["vantage-b", "region:eu"])
  assert.deepEqual(units["relay:mumbai"], ["region:eu", "region:us"])
  assert.deepEqual(units["api_auth"], ["vantage-b", "region:eu", "region:us"])
  assert.deepEqual(units["api_health"], ["vantage-b", "region:eu", "region:us", "cloudflare"]) // the Worker's own vote only where a unit names it
  for (const vs of Object.values(units)) assert.ok(!vs.includes("@regions") && !vs.includes("vantage-a"))
})

test("a unit with no decision yet is 'new / collecting data' on its own row and never turns the page delayed; green after five passes", async () => {
  await setNodes(NODES)
  await db.prepare("DELETE FROM reports").run()
  for (let i = 0; i < 7; i++) await minuteQ()
  await setNodes([...NODES, node("ap-1", "relay", "Singapore")]) // enrolled in the panel
  const page = (q: Awaited<ReturnType<typeof minuteQ>>) => overall({ now: q.now, at: q.now, delayed: false, public: { components: q.comps, incidents: [], maintenance: [] } } as unknown as Payload)
  let q = await minuteQ()
  assert.equal(q.units["relay:ap-1"], "new")
  assert.equal(q.comps.find((c) => c.id === "relays")!.state, "operational") // the new row says nothing about the component
  assert.equal(page(q), "operational") // never "Status data delayed" for a node that is just starting
  for (let i = 0; i < 3; i++) q = await minuteQ()
  assert.equal(q.units["relay:ap-1"], "new")
  for (let i = 0; i < 3; i++) q = await minuteQ()
  assert.equal(q.units["relay:ap-1"], "operational")
  // a node no probe ever reports: new for 30 minutes, then delayed (it must not hide forever)
  await setNodes([...NODES, node("xx-9", "relay", "Nowhere")])
  const all = (await loadCatalog(db)).vantages
  q = await minuteQ({}, all)
  assert.equal(q.units["relay:xx-9"], "new")
  qi += 31
  q = await minuteQ({}, all)
  assert.equal(q.units["relay:xx-9"], "delayed")
  await setNodes(NODES)
})

// Canary alerts: signed lines from a node probe, stored once by id, one mail per post, a bounded log with an authenticated pull.
const MAILENV = () => ({ ...env(), MAIL_ENDPOINT: "https://mail.test/send", MAIL_KEY: "mk", MAIL_FROM: "status@example.test", ALERT_MAIL_TO: "owner@example.test", ALERTS_TOKEN: "read-secret" }) as Env
const aline = (i: number, over: object = {}) => ({ id: `alert-${String(i).padStart(6, "0")}`, kind: "red", step: "exec_b_to_a", text: `canary-eu -> canary-us: step ${i} failed`, at: "2026-12-02T12:00:00Z", ...over })
async function postAlert(lines: unknown[], e: Env = MAILENV(), { key = "k-anvit", vantage = "vantage-b", ts = Date.now(), raw }: { key?: string; vantage?: string; ts?: number; raw?: string } = {}) {
  const body = raw ?? JSON.stringify({ vantage, ts, lines })
  return call(new Request("https://status.test/api/probe/alert", { method: "POST", body, headers: { "x-status-signature": await sign(key, `${vantage}\n${ts}\n${body}`) } }), e, ctx)
}
async function withMail<T>(run: (sent: { to: string[]; subject: string; html: string }[]) => Promise<T>, status = 200): Promise<T> {
  const real = globalThis.fetch, sent: { to: string[]; subject: string; html: string }[] = []
  globalThis.fetch = (async (_u: unknown, init: RequestInit) => { sent.push(JSON.parse(String(init.body))); return new Response("{}", { status }) }) as typeof fetch
  try { return await run(sent) } finally { globalThis.fetch = real }
}
const alertRows = async () => (await db.prepare("SELECT id, mailed FROM alerts ORDER BY seq").all<{ id: string; mailed: number }>()).results

test("two posts of one vantage in the same minute are merged, the later result of a unit wins; a no-internet post clears the minute", async () => {
  await db.prepare("DELETE FROM reports").run()
  const t = minute(Date.UTC(2026, 10, 25, 8, 0, 0))
  await saveReport(db, "vantage-b", t + 1_000, t + 1_000, true, "t", { api_health: [1, 10], api_read: [1, 10] }) // the checks
  await saveReport(db, "vantage-b", t + 30_000, t + 30_000, true, "t", { exec: [0, 20, "boom"], api_read: [0, 12] }) // the canary steps, 29 s later
  const row = await db.prepare("SELECT results, ts FROM reports WHERE vantage = 'vantage-b'").first<{ results: string; ts: number }>()
  assert.deepEqual(JSON.parse(row!.results), { api_health: [1, 10], api_read: [0, 12], exec: [0, 20, "boom"] })
  assert.equal(row!.ts, t + 30_000)
  await saveReport(db, "vantage-b", t + 50_000, t + 50_000, false, "t", {})
  assert.deepEqual(await db.prepare("SELECT net_ok, results FROM reports WHERE vantage = 'vantage-b'").first(), { net_ok: 0, results: "{}" })
})

test("alerts: a bad signature, an unknown vantage, a stale post and an oversize body are refused and store nothing", async () => {
  await db.prepare("DELETE FROM alerts").run()
  assert.equal((await postAlert([aline(1)], MAILENV(), { key: "wrong" })).status, 401)
  assert.equal((await postAlert([aline(1)], MAILENV(), { key: "k-eu" })).status, 401) // another host's key
  assert.equal((await postAlert([aline(1)], MAILENV(), { vantage: "vantage-z", key: "k-anvit" })).status, 401)
  assert.equal((await postAlert([aline(1)], MAILENV(), { vantage: "cloudflare", key: "k-anvit" })).status, 401) // the Worker's own vantage has no key
  assert.equal((await postAlert([aline(1)], MAILENV(), { ts: Date.now() - 600_000 })).status, 401)
  const big = await postAlert([aline(1, { text: "x".repeat(300) })], MAILENV(), { raw: JSON.stringify({ vantage: "vantage-b", ts: Date.now(), lines: [], pad: "x".repeat(9000) }) })
  assert.equal(big.status, 413)
  assert.equal((await postAlert([], MAILENV())).status, 400)
  assert.equal((await postAlert(Array.from({ length: 21 }, (_, i) => aline(i)), MAILENV())).status, 400)
  assert.equal((await postAlert([aline(1)], MAILENV(), { raw: "not json" })).status, 401) // an unreadable body never reaches the lines
  // a signed alert post replayed against the probe endpoint is no heartbeat: it carries no net_ok
  const replay = JSON.stringify({ vantage: "vantage-b", ts: Date.now(), lines: [aline(1)] })
  const probe = new Request("https://status.test/api/probe", { method: "POST", body: replay, headers: { "x-status-signature": await sign("k-anvit", `vantage-b\n${JSON.parse(replay).ts}\n${replay}`) } })
  assert.equal((await call(probe, MAILENV(), ctx)).status, 401)
  assert.deepEqual(await alertRows(), [])
})

test("alerts: a line is stored and mailed once however often it is posted; one mail covers a post", async () => {
  await db.prepare("DELETE FROM alerts").run()
  await withMail(async (sent) => {
    const first = await postAlert([aline(1), aline(2, { kind: "recovered", step: "ssh_b_to_a" })])
    assert.equal(first.status, 200)
    const out = (await first.json()) as { accepted: string[]; rejected: unknown[]; mail: string }
    assert.deepEqual(out.accepted, ["alert-000001", "alert-000002"])
    assert.equal(out.mail, "sent")
    assert.equal(sent.length, 1) // one mail for the post
    assert.deepEqual(sent[0].to, ["owner@example.test"])
    assert.match(sent[0].subject, /RED exec_b_to_a \(vantage-b\) \(\+1 more\)/)
    const again = (await (await postAlert([aline(1), aline(2, { kind: "recovered", step: "ssh_b_to_a" })])).json()) as { accepted: string[]; mail: string }
    assert.deepEqual(again.accepted, ["alert-000001", "alert-000002"]) // a duplicate is accepted so the node drops it from its spool
    assert.equal(again.mail, "off")
    assert.equal(sent.length, 1) // and not mailed again
    await postAlert([aline(3), aline(3)]) // the same id twice in one post: one row
    assert.equal(sent.length, 2)
  })
  assert.deepEqual((await alertRows()).map((r) => [r.id, r.mailed]), [["alert-000001", 1], ["alert-000002", 1], ["alert-000003", 1]])
})

test("alerts: a badly shaped line is rejected by itself, the rest of the post is kept; no mail config still stores", async () => {
  await db.prepare("DELETE FROM alerts").run()
  const bad = [aline(10, { kind: "weird" }), aline(11, { text: "two\nlines" }), aline(12, { text: "x".repeat(301) }), { id: "short" }, "junk", aline(13, { at: "not a date" })]
  const res = await postAlert([...bad, aline(14)], { ...MAILENV(), ALERT_MAIL_TO: undefined } as Env)
  const out = (await res.json()) as { accepted: string[]; rejected: (string | null)[]; mail: string }
  assert.deepEqual(out.accepted, ["alert-000014"])
  assert.equal(out.rejected.length, 6)
  assert.equal(out.mail, "off")
  assert.deepEqual((await alertRows()).map((r) => r.id), ["alert-000014"])
})

test("alerts: a failing mail provider never loses the line", async () => {
  await db.prepare("DELETE FROM alerts").run()
  await withMail(async () => {
    const out = (await (await postAlert([aline(20)])).json()) as { accepted: string[]; mail: string }
    assert.deepEqual(out.accepted, ["alert-000020"])
    assert.equal(out.mail, "failed")
  }, 503)
  assert.deepEqual(await alertRows(), [{ id: "alert-000020", mailed: 0 }])
})

test("alerts: one vantage may add 120 new lines an hour; resending known lines is never limited", async () => {
  await db.prepare("DELETE FROM alerts").run()
  const e = { ...MAILENV(), ALERT_MAIL_TO: undefined } as Env
  for (let post = 0; post < 6; post++) assert.equal((await postAlert(Array.from({ length: 20 }, (_, i) => aline(100 + post * 20 + i)), e)).status, 200)
  const over = await postAlert([aline(900)], e)
  assert.equal(over.status, 429)
  assert.equal(over.headers.get("retry-after"), "60")
  assert.equal((await postAlert([aline(100)], e)).status, 200) // already known: accepted again, not counted
  assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM alerts").first<{ n: number }>())!.n, 120)
  await db.prepare("INSERT INTO alerts (vantage, id, kind, step, text, at, received) VALUES ('vantage-b', 'over-limit-1', 'red', 's', 't', 'a', ?)").bind(Date.now()).run() // 121 in the hour (two posts raced)
  assert.equal((await postAlert([aline(101), aline(102)], e)).status, 200) // a spool of known lines still drains
  assert.equal((await postAlert([{ id: "bad" }], e)).status, 200) // and an all-rejected post is answered, not rate-limited
  assert.equal((await postAlert([aline(901)], e)).status, 429)
})

test("alerts: the pull endpoint needs its own token, is absent without one, pages by seq, and the log stays bounded", async () => {
  await db.prepare("DELETE FROM alerts").run()
  const e = { ...MAILENV(), ALERT_MAIL_TO: undefined } as Env
  await postAlert([aline(1), aline(2), aline(3)], e)
  const pull = (query: string, token = "read-secret", ev = e) => call(new Request(`https://status.test/api/alerts${query}`, { headers: { authorization: `Bearer ${token}` } }), ev, ctx)
  assert.equal((await pull("", "read-secret", { ...e, ALERTS_TOKEN: undefined } as Env)).status, 404)
  assert.equal((await pull("", "wrong")).status, 401)
  assert.equal((await pull("", "admin-secret")).status, 401) // the admin token is not a read key
  assert.equal((await call(new Request("https://status.test/api/alerts"), e, ctx)).status, 401)
  const all = (await (await pull("")).json()) as { alerts: { seq: number; id: string; vantage: string; kind: string; step: string; text: string; at: string; received: number }[]; next: number }
  assert.deepEqual(all.alerts.map((a) => a.id), ["alert-000001", "alert-000002", "alert-000003"])
  assert.equal(all.next, all.alerts[2].seq)
  assert.deepEqual(Object.keys(all.alerts[0]).sort(), ["at", "id", "kind", "mailed", "received", "seq", "step", "text", "vantage"])
  assert.equal((await pull("?after=Infinity&limit=NaN")).status, 200) // junk query values fall back to the defaults
  assert.equal((await call(new Request("https://status.test/api/alerts", { headers: { authorization: "read-secret" } }), e, ctx)).status, 401) // the Bearer scheme is required
  const rest = (await (await pull(`?after=${all.alerts[0].seq}&limit=1`)).json()) as { alerts: { id: string }[]; next: number }
  assert.deepEqual(rest.alerts.map((a) => a.id), ["alert-000002"])
  const none = (await (await pull(`?after=${all.next}`)).json()) as { alerts: unknown[]; next: number }
  assert.deepEqual([none.alerts.length, none.next], [0, all.next])
  // bounded: more than 1000 rows are cut to the newest 1000 by the next hourly prune
  const now = Date.now()
  await db.batch(Array.from({ length: 1100 }, (_, i) => db.prepare("INSERT INTO alerts (vantage, id, kind, step, text, at, received) VALUES ('vantage-b', ?, 'red', 's', 't', 'a', ?)").bind(`bulk-${String(i).padStart(5, "0")}`, now)))
  await db.prepare("DELETE FROM kv WHERE k = 'pruned_hour'").run() // the prune of this hour has not run yet
  await evaluate(db, now)
  assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM alerts").first<{ n: number }>())!.n, 1000)
  assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM alerts WHERE id = 'alert-000001'").first<{ n: number }>())!.n, 0) // the oldest went
  await db.prepare("DELETE FROM alerts").run()
})

test("quorum: a region's probe host signs in only for a region the inventory lists", async () => {
  const post = async (vantage: string, key: string) => {
    const body = JSON.stringify({ vantage, ts: Date.now(), net_ok: true, build: "t", results: [] })
    return call(new Request("https://status.test/api/probe", { method: "POST", body, headers: { "x-status-signature": await sign(key, `${vantage}\n${JSON.parse(body).ts}\n${body}`) } }), QENV())
  }
  assert.equal((await post("region:us-west-1", "k-us")).status, 200)
  assert.equal((await post("region:us-west-1", "wrong")).status, 401)
  assert.equal((await post("region:nowhere", "k-us")).status, 401) // not in the inventory: a typo cannot count as an outside region
  await setNodes(NODES) // eu-1 and us-west-1 stay listed, mumbai goes
  await setNodes([node("eu-1", "relay", "Frankfurt")])
  assert.equal((await post("region:us-west-1", "k-us")).status, 401) // its last node left the inventory
  await setNodes(NODES)
})

test("an admin write refreshes incident text but never makes old decisions look fresh", async () => {
  const old = Date.now() - 600_000
  await evaluate(db, old)
  await db.prepare("DELETE FROM kv WHERE k = 'uptime_minute'").run() // the real clock must not claim the minute for the fixed-date tests that follow
  await buildSnapshot(db, old)
  const r = await admin("/api/admin/incidents", { title: "Noted", body: "Looking.", components: ["api"] })
  assert.equal(r.status, 201)
  const res = (await (await call(new Request("https://status.test/api/page"), env())).json()) as { delayed: boolean; at: number }
  assert.equal(res.at, old)
  assert.equal(res.delayed, true)
})

test("freshness is judged on the unrounded receipt time", async () => {
  const base = minute(Date.UTC(2026, 10, 19, 3, 0, 0))
  await db.prepare("DELETE FROM reports").run() // earlier tests post reports stamped with the real clock, which is later than this fixed date once the day has passed
  for (let i = 4; i >= 0; i--) for (const v of ["vantage-b", "region:eu-1"]) await saveReport(db, v, base - i * 60_000 + 59_000, base - i * 60_000 + 59_000, true, "t", report(v))
  await evaluate(db, base + 59_000 + 170_000) // 170 s after the last receipt (a floored timestamp would read 229 s)
  const comps = (await buildSnapshot(db, base + 229_000)).public.components
  assert.equal(comps.find((c) => c.id === "api")!.state, "operational")
  await evaluate(db, base + 59_000 + 200_000)
  assert.equal((await buildSnapshot(db, base + 260_000)).public.components.find((c) => c.id === "api")!.state, "delayed")
})

test("probe posts: a replay is refused and a second post within 20 s is rate limited", async () => {
  await db.prepare("DELETE FROM reports WHERE vantage = 'vantage-b'").run()
  const first = await signed("vantage-b", "k-anvit", {})
  const copy = first.clone()
  assert.equal((await call(first, env())).status, 200)
  assert.equal((await call(copy, env())).status, 409) // the same signed body again
  const quick = await signed("vantage-b", "k-anvit", { ts: Date.now() + 1000 })
  assert.equal((await call(quick, env())).status, 429)
})

test("cron: a malformed CHECKS secret does not stop the decision, and a retried minute counts once", async () => {
  const e = { ...env(), NET_CHECK_URL: "http://127.0.0.1:9/", CHECKS: "{not json" } as Env
  const t = Date.UTC(2026, 10, 20, 4, 0, 10)
  await tick(e, t)
  const count = async () => (await db.prepare("SELECT SUM(up + degraded + down + delayed) AS n FROM uptime_day WHERE day = '2026-11-20' AND component = 'api'").first<{ n: number | null }>())?.n ?? 0
  const once = await count()
  await tick(e, t + 20_000) // the same minute again (a cron retry)
  assert.equal(await count(), once)
  assert.equal(once, 1)
  await tick(e, t + 70_000)
  assert.equal(await count(), 2)
})

test("delayed minutes are their own bucket: not in the percentage, shown as unknown on a mostly unmeasured day", async () => {
  const t = Date.UTC(2026, 10, 21, 5, 0, 0)
  for (let i = 0; i < 12; i++) await evaluate(db, t + i * 60_000) // nothing reports: every minute is delayed
  const day = (await db.prepare("SELECT up, degraded, down, delayed FROM uptime_day WHERE day = '2026-11-21' AND component = 'relays'").first<{ up: number; degraded: number; down: number; delayed: number }>())!
  assert.equal(day.delayed, 12)
  assert.equal(day.up + day.down, 0)
  assert.equal(uptimeBar({ day: "d", ...day }), "unknown")
  assert.equal(uptimePercent([{ day: "d", ...day }]), null)
  assert.equal(uptimePercent([{ day: "d", up: 1400, degraded: 40, down: 0, delayed: 500 }]), 99.17)
  assert.equal(uptimePercent([{ day: "d", up: 600, degraded: 0, down: 0, delayed: 0 }]), null) // under a day measured: no percentage
})

test("subscribe: the daily quota is spent only by a confirmation mail that was sent", async () => {
  const mail = { ...env(), MAIL_ENDPOINT: "https://mail.example.test/emails", MAIL_KEY: "k", MAIL_FROM: "Status <s@example.test>", PUBLIC_ORIGIN: "https://status.test" } as Env
  const quota = async () => Number((await db.prepare("SELECT v FROM kv WHERE k LIKE 'sub:%'").first<{ v: string }>())?.v ?? 0)
  const post = (email: string) => call(new Request("https://status.test/api/subscribe", { method: "POST", body: JSON.stringify({ email }) }), mail)
  const realFetch = globalThis.fetch
  try {
    globalThis.fetch = (async () => new Response("down", { status: 503 })) as typeof fetch
    assert.equal((await post("one@example.test")).status, 502)
    assert.equal(await quota(), 0)
    globalThis.fetch = (async () => new Response("{}", { status: 200 })) as typeof fetch
    assert.equal((await post("two@example.test")).status, 200)
    assert.equal(await quota(), 1)
  } finally { globalThis.fetch = realFetch }
})

test("a snapshot build that started earlier never overwrites one that started later", async () => {
  const t = Date.now()
  const r = await admin("/api/admin/incidents", { title: "Newer", body: "Newest incident.", components: ["api"] })
  assert.equal(r.status, 201)
  await buildSnapshot(db, t, t + 10_000) // a newer build, with the incident
  await db.prepare("DELETE FROM incidents WHERE title = 'Newer'").run()
  await buildSnapshot(db, t, t + 5_000) // an older build that read after the delete must not win
  assert.ok((await readSnapshot(db))!.public.incidents.some((i) => i.title === "Newer"))
  await buildSnapshot(db, t, t + 20_000) // a later one replaces it
  assert.ok(!(await readSnapshot(db))!.public.incidents.some((i) => i.title === "Newer"))
})

test("an unreadable report row is skipped and the decision still runs", async () => {
  const t = Date.UTC(2026, 10, 22, 6, 0, 0)
  await db.prepare("INSERT INTO reports (vantage, bucket, ts, probe_ts, net_ok, build, results) VALUES ('vantage-b', ?, ?, 1, 1, 'x', '{not json')").bind(minute(t), t).run()
  await evaluate(db, t + 30_000)
  assert.equal(Number((await db.prepare("SELECT v FROM kv WHERE k = 'evaluated_at'").first<{ v: string }>())!.v), t + 30_000)
})

test("replay: an exact copy is refused, but a clock that ran ahead and came back does not lock the probe out", async () => {
  const t = Date.UTC(2026, 10, 22, 7, 0, 0)
  await db.prepare("DELETE FROM reports").run() // earlier tests left newer reports for this probe host
  assert.equal(await admitProbe(db, "vantage-b", t, t + 90_000), "ok") // the probe's clock is 90 s fast
  await saveReport(db, "vantage-b", t, t + 90_000, true, "x", {})
  assert.equal(await admitProbe(db, "vantage-b", t + 30_000, t + 90_000), "replayed") // the same signed body again
  assert.equal(await admitProbe(db, "vantage-b", t + 60_000, t + 60_000), "ok") // corrected clock: older signed time, new data
})

test("two evaluations of the same minute at once count the uptime once", async () => {
  const t = Date.UTC(2026, 10, 23, 8, 0, 10)
  await Promise.all([evaluate(db, t), evaluate(db, t + 5000)])
  const n = (await db.prepare("SELECT SUM(up + degraded + down + delayed) AS n FROM uptime_day WHERE day = '2026-11-23' AND component = 'api'").first<{ n: number }>())!.n
  assert.equal(n, 1)
})

test("a unit never seen before is not green on its first healthy sample", async () => {
  await db.prepare("DELETE FROM unit_state WHERE unit = 'api_read'").run()
  const t = Date.UTC(2026, 10, 24, 9, 0, 0)
  for (const v of ["vantage-b", "region:eu-1"]) await saveReport(db, v, t + 5_000, t + 5_000, true, "t", report(v))
  await evaluate(db, t + 10_000)
  assert.equal((await db.prepare("SELECT state FROM unit_state WHERE unit = 'api_read'").first<{ state: string }>())!.state, "new") // not green, and "new / collecting data" rather than "delayed" (page banner)
})

test("subscribe: a failed send does not make the retry look like 'already sent'", async () => {
  const mail = { ...env(), MAIL_ENDPOINT: "https://mail.example.test/emails", MAIL_KEY: "k", MAIL_FROM: "S <s@example.test>", PUBLIC_ORIGIN: "https://status.test" } as Env
  const post = () => call(new Request("https://status.test/api/subscribe", { method: "POST", body: JSON.stringify({ email: "retry@example.test" }) }), mail)
  const real = globalThis.fetch
  const sent: string[] = []
  try {
    globalThis.fetch = (async () => new Response("down", { status: 503 })) as typeof fetch
    assert.equal((await post()).status, 502)
    globalThis.fetch = (async (_u: unknown, init: RequestInit) => { sent.push(String(init.body)); return new Response("{}") }) as typeof fetch
    assert.equal((await post()).status, 200)
    assert.equal(sent.length, 1) // the retry really sent the mail
  } finally { globalThis.fetch = real }
})

test("confirm and unsubscribe links only act on POST (a mailbox scanner's GET changes nothing)", async () => {
  await db.prepare("INSERT OR REPLACE INTO subscribers (email, token, confirmed, created, last_mail) VALUES ('c@example.test', 'tok123', 0, 1, 0)").run()
  const get = await call(new Request("https://status.test/api/confirm?t=tok123"), env())
  assert.match(await get.text(), /<form method="post"/)
  assert.equal((await db.prepare("SELECT confirmed FROM subscribers WHERE token = 'tok123'").first<{ confirmed: number }>())!.confirmed, 0)
  const form = new URLSearchParams({ t: "tok123" })
  const post = await call(new Request("https://status.test/api/confirm", { method: "POST", body: form }), env())
  assert.match(await post.text(), /You will get an email/)
  assert.equal((await db.prepare("SELECT confirmed FROM subscribers WHERE token = 'tok123'").first<{ confirmed: number }>())!.confirmed, 1)
})

test("admin: a retried write with the same idempotency key creates one incident; mail failures are reported; no token means closed", async () => {
  const mail = { ...env(), MAIL_ENDPOINT: "https://mail.example.test/emails", MAIL_KEY: "k", MAIL_FROM: "S <s@example.test>", PUBLIC_ORIGIN: "https://status.test" } as Env
  await db.prepare("INSERT OR REPLACE INTO subscribers (email, token, confirmed, created, last_mail) VALUES ('m@example.test', 'tokm', 1, 1, 0)").run()
  const create = (headers: Record<string, string>) => call(new Request("https://status.test/api/admin/incidents", { method: "POST", headers: { authorization: "Bearer admin-secret", "content-type": "application/json", ...headers }, body: JSON.stringify({ title: "Once", body: "One incident.", components: ["api"] }) }), mail)
  const real = globalThis.fetch
  try {
    globalThis.fetch = (async () => new Response("down", { status: 500 })) as typeof fetch
    const first = (await (await create({ "idempotency-key": "key-0000001" })).json()) as { id: string; mail: { failed: number } }
    assert.ok(first.mail.failed >= 1) // every confirmed subscriber failed
    const again = (await (await create({ "idempotency-key": "key-0000001" })).json()) as { id: string; replayed?: boolean }
    assert.equal(again.id, first.id)
    assert.equal(again.replayed, true)
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM incidents WHERE title = 'Once'").first<{ n: number }>())!.n, 1)
    assert.equal((await create({ "idempotency-key": "x" })).status, 400)
  } finally { globalThis.fetch = real }
  const closed = await call(new Request("https://status.test/api/admin/state", { headers: { authorization: "Bearer " } }), { ...env(), ADMIN_TOKEN: "" } as Env)
  assert.equal(closed.status, 503)
  const multiline = await admin("/api/admin/incidents", { title: "two\nlines", body: "x", components: ["api"] })
  assert.equal(multiline.status, 400)
})

// ---- webhooks
const hook = (path: string, body: object) => call(new Request(`https://status.test/api/webhook/${path}`, { method: "POST", body: JSON.stringify(body) }), env())
type Call = { url: string; init: RequestInit }
/** Replace fetch for the webhook endpoint "https://hooks.example.test/x": answers the challenge, then follows `mode`. */
function fakeEndpoint(mode: { ok: boolean }) {
  const calls: Call[] = []
  const real = globalThis.fetch
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    calls.push({ url: String(url), init })
    const body = JSON.parse(String(init.body))
    if (body.type === "verification") return new Response(JSON.stringify({ challenge: body.challenge }))
    return new Response("{}", { status: mode.ok ? 200 : 500 })
  }) as typeof fetch
  return { calls, restore: () => { globalThis.fetch = real } }
}

test("webhook urls: https on a named public host only", () => {
  assert.ok(validUrl("https://hooks.example.test/x"))
  for (const bad of ["http://hooks.example.test/x", "https://127.0.0.1/x", "https://localhost/x", "https://user:pw@hooks.example.test/x", "https://[::1]/x", "https://intranet/x", "ftp://a.test/x", 5, "x".repeat(600)]) assert.equal(validUrl(bad), null, String(bad))
})

test("webhook subscribe needs the challenge answered; deliveries are signed; retries back off; success clears the queue", async () => {
  const mode = { ok: false }
  const fake = fakeEndpoint(mode)
  try {
    const bad = await hook("subscribe", { url: "http://hooks.example.test/x" })
    assert.equal(bad.status, 400)
    const sub = (await (await hook("subscribe", { url: "https://hooks.example.test/x" })).json()) as { id: string; secret: string; unsubscribe_token: string }
    assert.match(sub.secret, /^whsec_[0-9a-f]{48}$/)
    assert.equal((await hook("subscribe", { url: "https://hooks.example.test/x" })).status, 409)
    // an incident: the first delivery is tried at once and fails (endpoint down)
    const t = Date.now()
    const created = await admin("/api/admin/incidents", { title: "Hook test", body: "Testing webhooks.", components: ["api"] })
    assert.equal(created.status, 201)
    const delivery = fake.calls.filter((c) => JSON.parse(String(c.init.body)).type === "incident.created")
    assert.equal(delivery.length, 1)
    const sent = delivery[0]
    const headers = sent.init.headers as Record<string, string>
    const [tPart, vPart] = headers["x-paperboat-signature"].split(",")
    const stamp = tPart.slice(2)
    assert.equal(vPart.slice(3), await sign(sub.secret, `${stamp}.${String(sent.init.body)}`)) // the receiver can verify the body
    let row = (await db.prepare("SELECT attempts, next_at FROM webhook_queue").first<{ attempts: number; next_at: number }>())!
    assert.equal(row.attempts, 1)
    assert.ok(row.next_at >= t + BACKOFF_MS[0] - 5000 && row.next_at <= Date.now() + BACKOFF_MS[0])
    // not due yet: nothing is sent; due and still down: the next backoff step
    const before = fake.calls.length
    await deliverDue(env(), t + 30_000)
    assert.equal(fake.calls.length, before)
    await deliverDue(env(), row.next_at + 1)
    row = (await db.prepare("SELECT attempts, next_at FROM webhook_queue").first<{ attempts: number; next_at: number }>())!
    assert.equal(row.attempts, 2)
    // the endpoint recovers: the same delivery id arrives and the queue empties
    mode.ok = true
    const firstId = (fake.calls[before].init.headers as Record<string, string>)["x-paperboat-delivery"]
    await deliverDue(env(), row.next_at + 1)
    assert.equal((fake.calls[fake.calls.length - 1].init.headers as Record<string, string>)["x-paperboat-delivery"], firstId)
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM webhook_queue").first<{ n: number }>())!.n, 0)
    // unsubscribe by token
    assert.equal((await hook("unsubscribe", { token: "0".repeat(32) })).status, 404)
    assert.equal((await hook("unsubscribe", { token: sub.unsubscribe_token })).status, 200)
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM webhooks").first<{ n: number }>())!.n, 0)
  } finally { fake.restore() }
})

test("a webhook that never answers is given up on after the last backoff step and removed after repeated give-ups", async () => {
  const mode = { ok: false }
  const fake = fakeEndpoint(mode)
  try {
    await hook("subscribe", { url: "https://dead.example.test/x" })
    let now = Date.now()
    for (let event = 0; event < MAX_ABANDONED; event++) {
      await admin("/api/admin/incidents", { title: `Dead ${event}`, body: "x", components: ["api"] })
      for (let step = 0; step <= BACKOFF_MS.length; step++) { now += 13 * 3600_000; await deliverDue(env(), now) } // every retry becomes due
    }
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM webhooks WHERE url LIKE '%dead.example.test%'").first<{ n: number }>())!.n, 0)
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM webhook_queue").first<{ n: number }>())!.n, 0)
  } finally { fake.restore() }
})

test("a webhook endpoint that does not answer the challenge is refused and nothing is stored", async () => {
  const real = globalThis.fetch
  try {
    globalThis.fetch = (async () => new Response("no", { status: 200 })) as typeof fetch
    assert.equal((await hook("subscribe", { url: "https://silent.example.test/x" })).status, 422)
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM webhooks WHERE url LIKE '%silent%'").first<{ n: number }>())!.n, 0)
  } finally { globalThis.fetch = real }
})

test("prunes run once an hour; the page reads past days from the hourly copy and today's live, and drops a vantage silent for an hour", async () => {
  const t = Date.UTC(2027, 0, 10, 8, 0, 5)
  for (const stmt of ["DELETE FROM reports", "DELETE FROM uptime_day", "DELETE FROM kv WHERE k IN ('pruned_hour', 'uptime_past')"]) await db.prepare(stmt).run()
  const day = (d: string, up: number) => db.prepare("INSERT OR REPLACE INTO uptime_day (component, day, up) VALUES ('api', ?, ?)").bind(d, up).run()
  await day("2027-01-09", 7)
  await day("2027-01-10", 1)
  await saveReport(db, "vantage-b", t, t, true, "b1", report("vantage-b"))
  const view = async (now: number) => {
    const snap = await buildSnapshot(db, now)
    return { days: snap.public.components.find((c) => c.id === "api")!.days.map((d) => [d.day, d.up]), last: snap.admin.vantages.find((v) => v.vantage === "vantage-b")!.last }
  }
  assert.deepEqual(await view(t), { days: [["2027-01-09", 7], ["2027-01-10", 1]], last: t })
  await day("2027-01-09", 8)
  await day("2027-01-10", 2)
  assert.deepEqual((await view(t + 60_000)).days, [["2027-01-09", 7], ["2027-01-10", 2]]) // same hour: the copy of the past, today from the table
  assert.deepEqual((await view(t + 3_600_000)).days, [["2027-01-09", 8], ["2027-01-10", 2]]) // next hour: read again
  assert.equal((await view(t + 3_700_000)).last, null) // silent for over an hour, pruned or not
  const stored = async () => (await db.prepare("SELECT COUNT(*) AS n FROM reports WHERE ts = ?").bind(t).first<{ n: number }>())!.n
  await evaluate(db, t + 60_000) // prunes hour 8: the report is a minute old and stays
  await evaluate(db, t + 3_590_000)
  assert.equal(await stored(), 1)
  await evaluate(db, t + 3_700_000) // hour 9: over an hour old, deleted
  assert.equal(await stored(), 0)
})
