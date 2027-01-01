// Integration: the real Worker code on a local D1 (wrangler's getPlatformProxy), time driven by hand.
import { after, before, test } from "node:test"
import { deliverMails } from "../lib/mail.ts"
import { withMail } from "./sockets.ts"
import assert from "node:assert/strict"
import { mkdtempSync, readFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { getPlatformProxy } from "wrangler"
import { handle, incidentPage } from "../lib/api.ts"
import { BACKOFF_MS, MAX_ABANDONED, deliverDue, validUrl } from "../lib/webhook.ts"
import { tick } from "../lib/tick.ts"
import { cloudflareReport, firstNodes, parseResponse, sign, verifyProbe, type Https } from "../lib/probe.ts"
import {
  admitProbe,
  buildSnapshot,
  catalog,
  evaluate,
  loadCatalog,
  minute,
  readSnapshot,
  saveReport,
  type Reported,
} from "../lib/store.ts"
import { loadNodes, parseNodes, refreshDevices, refreshNodes, withNodes } from "../lib/nodes.ts"
import { uptimeBar, uptimePercent } from "../lib/uptime.ts"
import { overall, type Payload } from "../src/scripts/model.ts"
import type { Env, StatusNode } from "../lib/types.ts"

let db: D1Database
let dispose: () => Promise<void>
const env = () => ({ DB: db, PROBE_KEYS: JSON.stringify({ device: "k-device" }), ADMIN_TOKEN: "admin-secret" }) as Env
const later: Promise<unknown>[] = []
const ctx = {
  waitUntil(p: Promise<unknown>) {
    later.push(p)
  },
}
const call = async (request: unknown, e: Env, c = ctx) => {
  const res = await handle(request as Request, e, c)
  await Promise.all(later.splice(0))
  return res
}
const T0 = minute(Date.UTC(2026, 10, 18, 12, 0, 0))

before(async () => {
  const p = await getPlatformProxy<{ DB: D1Database }>({
    configPath: new URL("../wrangler.local.jsonc", import.meta.url).pathname,
    persist: { path: mkdtempSync(join(tmpdir(), "status-")) },
  })
  db = p.env.DB
  dispose = p.dispose
  for (const stmt of readFileSync(new URL("../lib/schema.sql", import.meta.url), "utf8")
    .replace(/^--.*$/gm, "")
    .split(";")
    .map((s) => s.trim())
    .filter(Boolean))
    await db.prepare(stmt).run()
  await refreshDevices(env()) // the devices are the PROBE_KEYS names
  await setNodes(NODES)
})
after(async () => dispose?.())

const node = (id: string, role: StatusNode["role"], region_name: string, name = ""): StatusNode => ({
  id,
  role,
  region: id,
  region_name,
  name,
  host: `${id}.node.example.test`,
  tcp_port: 443,
})
const NODES = [
  node("eu-1", "relay", "Frankfurt"),
  node("us-west-1", "relay", "Oregon", "pdx"),
  node("eu-1", "edge", "Frankfurt"),
  node("us-west-1", "edge", "Oregon", "pdx"),
]
let allUnits = catalog.components.flatMap((c) => c.units)
/** The server's managed node inventory as the Worker last stored it (lib/nodes.ts refreshNodes), and the units that follow from it. */
async function setNodes(nodes: StatusNode[]) {
  await db
    .prepare("INSERT INTO kv (k, v) VALUES ('nodes', ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v")
    .bind(JSON.stringify(nodes))
    .run()
  allUnits = (await loadCatalog(db)).components.flatMap((c) => c.units)
}
const inventory = async () => ({ cat: await loadCatalog(db), nodes: await loadNodes(db) })
/** every unit healthy except `bad` */
const report = (vantage: string, bad: string[] = [], ms = 100): Reported =>
  Object.fromEntries(
    allUnits
      .filter((u) => u.vantage === vantage)
      .map((u) => [u.feed ?? u.id, [bad.includes(u.feed ?? u.id) ? 0 : 1, ms] as [number, number]]),
  ) // by the name the vantage reports
async function minuteOf(i: number, badBy: Record<string, string[]> = {}, silent: string[] = []) {
  const now = T0 + i * 60_000 + 5_000
  for (const v of (await loadCatalog(db)).vantages)
    if (!silent.includes(v)) await saveReport(db, v, now, now, true, "test", report(v, badBy[v] ?? []))
  await evaluate(db, now)
  return (await buildSnapshot(db, now)).public.components
}
const state = (cs: Awaited<ReturnType<typeof minuteOf>>, id: string) => cs.find((c) => c.id === id)!.state

test("healthy for five minutes is operational everywhere", async () => {
  let cs: Awaited<ReturnType<typeof minuteOf>> = []
  for (let i = 0; i < 5; i++) cs = await minuteOf(i)
  assert.ok(
    cs.every((c) => c.state === "operational"),
    JSON.stringify(cs.map((c) => [c.id, c.state])),
  )
})

test("a unit only the device checks (exec) is admin-only: three failed minutes are red, recovery needs five passes, and the public page never moves", async () => {
  const bad = { device: ["exec"] }
  const exec = async () =>
    (await db.prepare("SELECT state FROM unit_state WHERE unit = 'device:exec'").first<{ state: string }>())!.state
  let cs = await minuteOf(5, bad)
  cs = await minuteOf(6, bad)
  assert.equal(await exec(), "operational") // two failures are not enough
  for (let i = 7; i < 10; i++) cs = await minuteOf(i, bad)
  assert.equal(await exec(), "major")
  assert.ok(
    cs.every((c) => c.state === "operational"),
    JSON.stringify(cs.map((c) => [c.id, c.state])),
  ) // the device feeds the admin view only
  assert.ok(!cs.some((c) => c.id.startsWith("device_")))
  for (let i = 10; i < 14; i++) cs = await minuteOf(i)
  assert.notEqual(await exec(), "operational") // four passes: not yet
  cs = await minuteOf(14)
  assert.equal(await exec(), "operational")
})

test("a relay is red when the Worker's connect fails it three times; the device failing it alone never touches the public page", async () => {
  const device = { device: ["device:relay:eu-1", "device:relay:us-west-1"] }
  let cs = await minuteOf(15, device)
  for (let i = 16; i < 20; i++) cs = await minuteOf(i, device)
  assert.equal(state(cs, "relays"), "operational")
  assert.equal(
    (await db.prepare("SELECT state FROM unit_state WHERE unit = 'device:relay:eu-1'").first<{ state: string }>())!
      .state,
    "major",
  ) // the admin view has it
  const worker = { cloudflare: ["relay:eu-1", "relay:us-west-1"] }
  for (let i = 20; i < 23; i++) cs = await minuteOf(i, worker)
  assert.equal(state(cs, "relays"), "major") // both relays down is a major component
  for (let i = 23; i < 28; i++) cs = await minuteOf(i)
  assert.equal(state(cs, "relays"), "operational")
})

test("a silent probe host (no internet, results discarded) never turns anything red or green: data goes delayed after 3 minutes", async () => {
  let cs: Awaited<ReturnType<typeof minuteOf>> = []
  for (let i = 28; i < 34; i++) cs = await minuteOf(i, {}, ["device", "cloudflare"])
  assert.ok(cs.every((c) => c.state === "delayed"))
  const stored = await db
    .prepare("SELECT COUNT(*) AS n FROM reports WHERE bucket >= ?")
    .bind(T0 + 28 * 60_000)
    .first<{ n: number }>()
  assert.equal(stored!.n, 0)
})

test("a vantage whose own internet is down sends a heartbeat but its results are discarded", async () => {
  const now = T0 + 40 * 60_000
  await saveReport(db, "device", now, now, false, "test", report("device", ["exec"]))
  const row = await db
    .prepare("SELECT net_ok, results FROM reports WHERE vantage = 'device' AND bucket = ?")
    .bind(minute(now))
    .first<{ net_ok: number; results: string }>()
  assert.deepEqual(row, { net_ok: 0, results: "{}" })
})

async function signed(vantage: string, key: string, body: object, tsOffset = 0) {
  const text = JSON.stringify({
    vantage,
    ts: Date.now() + tsOffset,
    net_ok: true,
    results: [{ unit: "api_health", ok: true, ms: 12 }],
    ...body,
  })
  const ts = JSON.parse(text).ts
  return new Request("https://status.test/api/probe", {
    method: "POST",
    body: text,
    headers: { "x-status-signature": await sign(key, `${vantage}\n${ts}\n${text}`) },
  })
}

test("probe writes need a valid signature for the vantage", async () => {
  assert.equal((await call(await signed("device", "k-device", {}), env(), ctx)).status, 200)
  assert.equal((await call(await signed("device", "wrong", {}), env(), ctx)).status, 401)
  assert.equal((await call(await signed("device", "k-device", {}, -600_000), env(), ctx)).status, 401) // replayed
  assert.equal((await call(await signed("cloudflare", "k-device", {}), env(), ctx)).status, 401) // the Worker's own vantage cannot be written from outside
  assert.equal((await call(await signed("vantage-z", "k-oracle", {}), env(), ctx)).status, 401) // not a declared vantage: refused even with a key
  const body = await signed("device", "k-device", {})
  const tampered = new Request(body.url, {
    method: "POST",
    headers: body.headers,
    body: (await body.text()).replace('"ok":true', '"ok":false'),
  })
  assert.equal((await call(tampered, env(), ctx)).status, 401)
})

test("public status is delayed when the last decision is older than 3 minutes, never green", async () => {
  const stale = Date.now() - 200_000
  await saveReport(db, "device", stale, stale, true, "t", report("device"))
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
  call(
    new Request(`https://status.test${path}`, {
      method: body ? "POST" : "GET",
      headers: { authorization: `Bearer ${token}`, "content-type": "application/json" },
      body: body && JSON.stringify(body),
    }),
    env(),
    ctx,
  )

test("incidents: admin only, human text, updates, resolve, feed", async () => {
  assert.equal((await admin("/api/admin/state", undefined, "nope")).status, 401)
  assert.equal((await admin("/api/admin/incidents", { title: "x", body: "y", components: ["nope"] })).status, 400)
  const created = (await (
    await admin("/api/admin/incidents", {
      title: "Relay trouble",
      body: "We are looking into it.",
      components: ["relays"],
    })
  ).json()) as { id: string; status: string; impact: string }
  assert.equal(created.status, "investigating")
  assert.equal(
    (await admin("/api/admin/incidents", { title: "x", body: "y", components: ["relays"], impact: "huge" })).status,
    400,
  )
  assert.equal(created.impact, "minor") // the default
  assert.equal(
    (
      (await (
        await admin(`/api/admin/incidents/${created.id}/updates`, {
          status: "monitoring",
          body: "m",
          impact: "critical",
        })
      ).json()) as { impact: string }
    ).impact,
    "critical",
  )
  assert.equal(
    (await admin(`/api/admin/incidents/${created.id}/updates`, { status: "monitoring", body: "m", impact: "huge" }))
      .status,
    400,
  )
  const upd = await admin(`/api/admin/incidents/${created.id}/updates`, { status: "resolved", body: "Fixed." })
  assert.equal(upd.status, 200)
  assert.equal(
    (await admin(`/api/admin/incidents/${created.id}/updates`, { status: "monitoring", body: "again" })).status,
    409,
  )
  const snap = (await readSnapshot(db))!
  assert.equal(snap.public.incidents[0].status, "resolved")
  assert.equal(snap.public.incidents[0].updates.length, 3)
  const feed = await (
    await call(new Request("https://status.test/api/feed.xml"), { ...env(), PUBLIC_ORIGIN: "https://status.test" }, ctx)
  ).text()
  assert.match(feed, /<title>\[resolved\] Relay trouble<\/title>/)
})

test("/incidents/<id> serves the page shell, 404 for an unknown id", async () => {
  const asked: string[] = []
  const e = {
    ...env(),
    ASSETS: {
      fetch: async (r: Request) => (
        asked.push(new URL(r.url).pathname),
        new Response("<shell>", { headers: { "content-type": "text/html" } })
      ),
    },
  } as unknown as Env
  const some = (await db.prepare("SELECT id FROM incidents LIMIT 1").first<{ id: string }>())!
  const ok = await incidentPage(new Request(`https://status.test/incidents/${some.id}`), e)
  assert.deepEqual([ok.status, await ok.text(), asked], [200, "<shell>", ["/incidents/"]])
  const none = await incidentPage(new Request("https://status.test/incidents/nope"), e)
  assert.deepEqual([none.status, await none.text()], [404, "<shell>"]) // the shell says "Incident not found"
  assert.equal(
    (await incidentPage(new Request(`https://status.test/incidents/${some.id}`, { method: "POST" }), e)).status,
    405,
  )
  assert.equal((await incidentPage(new Request(`https://status.test/incidents/${some.id}`), env())).status, 404) // no assets bound
})

test("maintenance window hides downtime from the component and is not counted", async () => {
  const now = Date.now()
  const r = await admin("/api/admin/maintenance", {
    title: "Relay move",
    components: ["relays"],
    starts: now - 1000,
    ends: now + 3_600_000,
  })
  assert.equal(r.status, 201)
  const snap = await buildSnapshot(db, now)
  assert.equal(snap.public.components.find((c) => c.id === "relays")!.state, "maintenance")
  assert.equal(
    (await admin("/api/admin/maintenance", { title: "bad", components: ["relays"], starts: now, ends: now - 1 }))
      .status,
    400,
  )
})

test("the server saying maintenance opens a window by itself, which counts as downtime, outlasts a silent server and closes when the check passes", async () => {
  const start = T0 + 40 * 86_400_000
  await db.prepare("DELETE FROM kv WHERE k = 'uptime_minute'").run() // the real clock is past this fixed date since 2026-12-28
  const windows = async () =>
    (
      await db
        .prepare("SELECT title, body, starts, ends FROM maintenance WHERE id LIKE 'auto-%' ORDER BY created")
        .all<{ title: string; body: string; starts: number; ends: number }>()
    ).results
  const down = async () =>
    (
      await db
        .prepare("SELECT down FROM uptime_day WHERE component = 'console' AND day = ?")
        .bind(new Date(start).toISOString().slice(0, 10))
        .first<{ down: number }>()
    )?.down ?? 0
  const end = start + 5 * 3_600_000
  assert.equal(
    (await evaluate(db, start, undefined, { text: "Moving the database.", end })).opened?.body,
    "Moving the database.",
  )
  await evaluate(db, start + 60_000, undefined, { text: "Nearly done.", end })
  assert.deepEqual(
    (await windows()).map((w) => [w.body, w.starts, w.ends, w.title]),
    [["Nearly done.", start, end, "Paperboat is under maintenance"]],
  )
  assert.equal(await down(), 2) // the console still loads, but nothing works: downtime
  const snap = await buildSnapshot(db, start + 60_000)
  assert.deepEqual(
    snap.public.components.filter((c) => c.state === "maintenance").map((c) => c.id),
    ["api", "relays", "edges", "console"],
  )
  await evaluate(db, start + 120_000) // the server is silent: the window stays until the expected end
  assert.equal((await windows())[0].ends, end)
  await evaluate(db, start + 180_000, undefined, { text: "" }) // no end named: an hour from the last word of it
  assert.deepEqual(
    (await windows()).map((w) => [w.ends, w.title]),
    [[start + 180_000 + 3_600_000, "Paperboat is under maintenance, end not known yet"]],
  )
  await evaluate(db, start + 240_000, undefined, null) // the check passes
  assert.deepEqual(
    (await windows()).map((w) => w.ends),
    [start + 240_000],
  )

  // Past the expected end, and after the window has run out, it is still the one window and the one webhook.
  const again = start + 600_000,
    due = again + 3_600_000
  assert.ok((await evaluate(db, again, undefined, { text: "Long.", end: due })).opened)
  assert.equal((await evaluate(db, due + 60_000, undefined, { text: "Long.", end: due })).opened, undefined)
  const later = due + 2 * 3_600_000
  assert.equal((await evaluate(db, later, undefined, { text: "Long." })).opened, undefined)
  assert.deepEqual(
    (await windows()).slice(1).map((w) => [w.starts, w.ends]),
    [[again, later + 3_600_000]],
  )
  await evaluate(db, later + 60_000, undefined, null)

  const planned = start + 86_400_000
  assert.equal(
    (
      await admin("/api/admin/maintenance", {
        title: "Planned",
        components: ["api"],
        starts: planned - 1000,
        ends: planned + 60_000,
      })
    ).status,
    201,
  )
  assert.equal((await evaluate(db, planned, undefined, { text: "x" })).opened, undefined) // announced already
  assert.equal((await windows()).length, 2)
  assert.ok((await evaluate(db, planned + 120_000, undefined, { text: "x" })).opened) // it overran what was announced
  await db
    .prepare("DELETE FROM maintenance WHERE starts >= ?")
    .bind(start - 1000)
    .run()
})

test("the Worker's Public read check reports the server's maintenance notice, and only a pass ends it", async () => {
  const real = globalThis.fetch
  let answer = () => new Response("{}")
  globalThis.fetch = (async (url: string) =>
    String(url).startsWith("https://net.") ? new Response("ok") : answer()) as typeof fetch
  const e = {
    ...env(),
    NET_CHECK_URL: "https://net.example.test/",
    CHECKS: JSON.stringify([{ unit: "api_read", url: "https://api.example.test/v1/client-configuration" }]),
  } as Env
  const said = async () => (await cloudflareReport(e, { cat: await loadCatalog(db), nodes: [] })).maintenance
  try {
    assert.equal(await said(), null)
    answer = () =>
      Response.json(
        { error: { code: "maintenance", details: { text: "Moving.", expected_end: "2026-12-24T09:00:00Z" } } },
        { status: 503 },
      )
    assert.deepEqual(await said(), { text: "Moving.", end: Date.parse("2026-12-24T09:00:00Z") })
    answer = () => Response.json({ error: { code: "unavailable" } }, { status: 503 })
    assert.equal(await said(), undefined)
    answer = () => {
      throw new Error("silent")
    }
    assert.equal(await said(), undefined)
  } finally {
    globalThis.fetch = real
  }
})

test("subscribe is off without mail configured and never errors the page", async () => {
  const res = await call(
    new Request("https://status.test/api/subscribe", {
      method: "POST",
      body: JSON.stringify({ email: "a@example.test" }),
    }),
    env(),
    ctx,
  )
  assert.equal(res.status, 503)
})

test("components follow the server's node inventory: an enrolled node appears, a removed one disappears, names come from region and label", async () => {
  const names = async () => {
    const comps = (await buildSnapshot(db, T0 + 40 * 60_000)).public.components
    return Object.fromEntries(
      ["relays", "edges"].map((id) => [id, comps.find((c) => c.id === id)!.units.map((u) => `${u.id}=${u.name}`)]),
    )
  }
  assert.deepEqual((await names()).relays, ["relays:region:eu-1=Frankfurt", "relays:region:us-west-1=Oregon"]) // one row per region, never a host
  await setNodes([...NODES, node("ap-1", "relay", "Singapore", "sin")]) // enrolled in the panel
  assert.deepEqual((await names()).relays.at(-1), "relays:region:ap-1=Singapore")
  assert.deepEqual(
    (await buildSnapshot(db, T0 + 40 * 60_000)).admin.hosts
      .filter((h) => h.component === "relays")
      .map((h) => `${h.id}=${h.name}`),
    ["relay:eu-1=Frankfurt · eu-1", "relay:us-west-1=Oregon · pdx", "relay:ap-1=Singapore · sin"],
  ) // the host detail stays for the admin view
  assert.equal((await names()).edges.length, 2) // one row per edge region
  // a probe may report the new unit now, and an unknown one is dropped
  const body = JSON.stringify({
    vantage: "device",
    ts: Date.now(),
    net_ok: true,
    build: "t",
    results: [
      { unit: "device:relay:ap-1", ok: true, ms: 5 },
      { unit: "device:relay:gone", ok: true, ms: 5 },
    ],
  })
  const parsed = await verifyProbe(
    env(),
    new Request("https://status.test/api/probe", {
      method: "POST",
      headers: { "x-status-signature": await sign("k-device", `device\n${JSON.parse(body).ts}\n${body}`) },
      body,
    }),
    body,
    Date.now(),
  )
  assert.deepEqual(Object.keys((parsed as { results: Reported }).results), ["device:relay:ap-1"])
  await setNodes(NODES.filter((n) => n.id !== "us-west-1")) // removed in the panel
  await evaluate(db, T0 + 41 * 60_000)
  assert.deepEqual((await names()).relays, ["relays:region:eu-1=Frankfurt"])
  assert.equal(await db.prepare("SELECT 1 AS x FROM unit_state WHERE unit = 'relay:us-west-1'").first(), null)
  await setNodes(NODES)
})

test("the Worker reads the inventory from the server; a malformed or failed answer keeps the last list", async () => {
  const good = { data: { nodes: [node("eu-1", "relay", "Frankfurt")] } }
  const real = globalThis.fetch
  const answer = (res: Response | Error) => {
    globalThis.fetch = (async () => {
      if (res instanceof Error) throw res
      return res
    }) as typeof fetch
  }
  const stored = async () =>
    JSON.parse((await db.prepare("SELECT v FROM kv WHERE k = 'nodes'").first<{ v: string }>())!.v) as StatusNode[]
  try {
    const e = { ...env(), STATUS_NODES_URL: "https://server.test/v1/operations/status/nodes", STATUS_NODES_TOKEN: "t" }
    answer(Response.json(good))
    await refreshNodes(e)
    assert.deepEqual(
      (await stored()).map((n) => n.id),
      ["eu-1"],
    )
    for (const bad of [
      Response.json({ data: { nodes: [{ id: "x", role: "db" }] } }),
      new Response("nope", { status: 503 }),
      new Error("offline"),
    ]) {
      answer(bad)
      await refreshNodes(e)
      assert.deepEqual(
        (await stored()).map((n) => n.id),
        ["eu-1"],
      )
    }
    assert.equal(parseNodes({ data: { nodes: [{ ...node("eu-1", "relay", "F"), tcp_port: 70000 }] } }), null)
    for (const host of ["a/b", "h?x", "u@h", " h", "-h", "10.0.0.1:80", ""])
      assert.equal(parseNodes({ data: { nodes: [{ ...node("eu-1", "relay", "F"), host }] } }), null, host)
    for (const region of ["", "x".repeat(64)])
      assert.equal(parseNodes({ data: { nodes: [{ ...node("eu-1", "relay", "F"), region }] } }), null, region)
    assert.equal(parseNodes({ data: { nodes: [node("eu-1", "relay", "F"), node("eu-1", "relay", "F")] } })!.length, 1) // a repeated role is one unit
  } finally {
    globalThis.fetch = real
    await setNodes(NODES)
  }
})

test("the server being down changes nothing on the page: the stored node list stays listed, is evaluated and accepts probe results", async () => {
  const real = globalThis.fetch
  const units = async () => {
    const snap = await buildSnapshot(db, T0 + 50 * 60_000)
    return [...snap.public.components.flatMap((c) => c.units.map((u) => u.id)), ...snap.admin.hosts.map((h) => h.id)]
  }
  try {
    const before = await units()
    assert.ok(before.includes("relay:eu-1") && before.includes("edge:us-west-1"))
    globalThis.fetch = (async () => {
      throw new Error("server unreachable")
    }) as typeof fetch
    const e = { ...env(), STATUS_NODES_URL: "https://server.test/v1/operations/status/nodes", STATUS_NODES_TOKEN: "t" }
    await tick(e, T0 + 50 * 60_000) // the cron: fetch fails, the stored list is kept, every unit is still decided
    assert.deepEqual(await units(), before)
    const now = T0 + 51 * 60_000
    await saveReport(db, "device", now, now, true, "test", report("device", ["device:relay:us-west-1"]))
    const { evidence } = await evaluate(db, now)
    for (const id of ["device:relay:eu-1", "device:relay:us-west-1"])
      // the device's results for the stored nodes were accepted and counted
      assert.ok(
        evidence[id].length === 1 && evidence[id][0].vantage === "device" && evidence[id][0].view !== "stale",
        id,
      )
  } finally {
    globalThis.fetch = real
    await setNodes(NODES)
  }
})

test("a probe host fetches the node list with a signed request only", async () => {
  const ask = async (key: string, vantage = "device", ts = Date.now()) =>
    call(
      new Request("https://status.test/api/probe/nodes", {
        headers: {
          "x-status-vantage": vantage,
          "x-status-ts": String(ts),
          "x-status-signature": await sign(key, `${vantage}\n${ts}\nnodes`),
        },
      }),
      env(),
    )
  const ok = await ask("k-device")
  assert.equal(ok.status, 200)
  assert.equal(((await ok.json()) as { nodes: StatusNode[] }).nodes.length, NODES.length)
  assert.equal((await ask("wrong")).status, 401)
  assert.equal((await ask("k-device", "device", Date.now() - 600_000)).status, 401)
  assert.equal((await ask("k-oracle", "vantage-z")).status, 401) // not a declared vantage
  assert.equal((await ask("k-device", "nobody")).status, 401)
})

test("catalog: unit ids are unique and every unit's vantage is declared", async () => {
  const ids = allUnits.map((u) => u.id)
  assert.equal(new Set(ids).size, ids.length)
  const declared = (await loadCatalog(db)).vantages
  for (const u of allUnits) assert.ok(declared.includes(u.vantage), `${u.id}: ${u.vantage}`)
})

// One probe device judges every node (it sits outside every region it checks); the Worker's own TCP connect votes beside it.
const QUORUM_NODES = [
  node("eu-1", "relay", "Frankfurt"),
  node("us-west-1", "relay", "Oregon"),
  node("india", "relay", "Mumbai"),
]
let qi = 100
/** One minute from every vantage that is not in `silent`; `bad` lists the units each reports failing. `units` holds every public row and every host's unit. */
async function minuteQ(bad: Record<string, string[]> = {}, silent: string[] = []) {
  const now = T0 + qi++ * 60_000 + 5_000
  for (const v of (await loadCatalog(db)).vantages)
    if (!silent.includes(v)) await saveReport(db, v, now, now, true, "test", report(v, bad[v] ?? []))
  const { evidence } = await evaluate(db, now)
  const full = await buildSnapshot(db, now)
  const snap = full.public
  const units = Object.fromEntries(
    [...full.admin.hosts, ...full.admin.checks, ...snap.components.flatMap((c) => c.units)].map((u) => [u.id, u.state]),
  )
  return { units, evidence, comps: snap.components, now }
}

test("the public page is decided by the Worker alone; the probe device's checks are admin-only units", async () => {
  await setNodes(QUORUM_NODES)
  await db.prepare("DELETE FROM reports").run() // earlier tests post on the real clock; these ones run on the simulated one
  const vs = Object.fromEntries(allUnits.map((u) => [u.id, u.vantage]))
  for (const id of ["api_auth", "api_signin", "exec", "ssh", "send", "env", "temporary_tunnels", "tunnel_url"])
    assert.equal(vs[`device:${id}`], "device", id)
  for (const id of ["device:relay:eu-1", "device:relay:india"]) assert.equal(vs[id], "device", id)
  for (const id of ["api_health", "api_read", "console_load", "release_meta", "relay:eu-1", "relay:india"])
    assert.equal(vs[id], "cloudflare", id)
  assert.deepEqual((await loadCatalog(db)).vantages, ["cloudflare", "device"])
  for (let i = 0; i < 5; i++) await minuteQ()
  const q = await minuteQ()
  assert.ok(Object.values(q.units).every((s) => s === "operational"))
  const snap = await buildSnapshot(db, q.now)
  assert.ok(
    snap.public.components.every((c) => !c.id.startsWith("device_")) &&
      !snap.public.components.some((c) => c.units.some((u) => u.id === "device:exec")),
  )
  assert.ok(
    snap.admin.checks.some((c) => c.id === "device:exec" && c.device === "device") &&
      snap.admin.checks.some((c) => c.id === "device:relay:eu-1"),
  )
  assert.equal(
    (await admin("/api/admin/incidents", { title: "t", body: "b", components: ["device_services"] })).status,
    400,
  ) // an incident names public components only
})

test("a device-only unit: three failed minutes are red, five passes recover it; a silent device is delayed there and moves nothing public", async () => {
  let q = await minuteQ()
  for (let i = 0; i < 2; i++) q = await minuteQ({ device: ["exec"] })
  assert.equal(q.units["device:exec"], "operational")
  q = await minuteQ({ device: ["exec"] })
  assert.equal(q.units["device:exec"], "major")
  assert.equal(q.units["device:ssh"], "operational")
  for (let i = 0; i < 5; i++) q = await minuteQ()
  assert.equal(q.units["device:exec"], "operational")
  for (let i = 0; i < 4; i++) q = await minuteQ({}, ["device"]) // the device is gone: its data goes stale
  assert.equal(q.units["device:exec"], "delayed")
  assert.equal(q.units["api_health"], "operational") // the public page does not depend on it
  assert.ok(q.comps.filter((c) => c.units.length > 0).every((c) => c.state === "operational")) // (the edges have no node in this fixture)
  for (let i = 0; i < 6; i++) q = await minuteQ()
  assert.equal(q.units["device:exec"], "operational")
})

test("a public unit is decided by the Worker only: a silent device changes nothing, three failed Worker checks are red, a silent Worker is delayed", async () => {
  for (const unit of ["api_health", "relay:eu-1"]) {
    for (let i = 0; i < 6; i++) await minuteQ()
    let q = await minuteQ()
    for (let i = 0; i < 6; i++) q = await minuteQ({}, ["device"])
    assert.equal(q.units[unit], "operational", unit)
    for (let i = 0; i < 2; i++) q = await minuteQ({ cloudflare: [unit] })
    assert.equal(q.units[unit], "operational", unit) // two failures are not enough
    q = await minuteQ({ cloudflare: [unit] })
    assert.equal(q.units[unit], "major", unit)
    for (let i = 0; i < 5; i++) q = await minuteQ()
    assert.equal(q.units[unit], "operational", unit)
    for (let i = 0; i < 4; i++) q = await minuteQ({}, ["cloudflare"])
    assert.equal(q.units[unit], "delayed", unit) // no data is never green
    for (let i = 0; i < 6; i++) q = await minuteQ()
  }
})

test("the public page has one row per region and service, never one per host; a region is as bad as its hosts say", async () => {
  await setNodes([...QUORUM_NODES, { ...node("eu-1", "relay", "Frankfurt", "fra-2"), id: "eu-1b", region: "eu-1" }]) // a second relay in eu-1
  await db.prepare("DELETE FROM reports").run()
  for (let i = 0; i < 6; i++) await minuteQ()
  const both = (id: string) => ({ cloudflare: [id] })
  let q = await minuteQ()
  assert.deepEqual(
    q.comps.find((c) => c.id === "relays")!.units.map((u) => u.id),
    ["relays:region:eu-1", "relays:region:us-west-1", "relays:region:india"],
  )
  for (let i = 0; i < 4; i++) q = await minuteQ(both("relay:eu-1b"))
  assert.equal(q.units["relay:eu-1b"], "major")
  assert.equal(q.units["relays:region:eu-1"], "degraded") // one of its two relays is down
  assert.equal(q.units["relays:region:us-west-1"], "operational")
  for (let i = 0; i < 6; i++) q = await minuteQ()
  assert.equal(q.units["relays:region:eu-1"], "operational")
  const shown = (await buildSnapshot(db, q.now)).public.components.flatMap((c) => c.units).map((u) => u.id)
  assert.ok(
    shown.every((id) => !/^(relay|edge):/.test(id)),
    shown.join(),
  ) // no host id on the public page
  await setNodes(QUORUM_NODES)
})

test("the Worker's own vantage connects to every managed node and reports one `relay:<id>` unit per node", async () => {
  await setNodes(QUORUM_NODES)
  const asked: string[] = []
  const tcp = async (host: string, port: number) => {
    asked.push(`${host}:${port}`)
    if (host.startsWith("india.")) throw new Error("connection refused")
  }
  const real = globalThis.fetch
  globalThis.fetch = (async () => new Response("ok")) as typeof fetch // the own-internet check
  try {
    const out = await cloudflareReport(
      { ...env(), NET_CHECK_URL: "https://net.example.test/" } as Env,
      await inventory(),
      tcp,
    )
    assert.deepEqual(asked.sort(), [
      "eu-1.node.example.test:443",
      "india.node.example.test:443",
      "us-west-1.node.example.test:443",
    ])
    assert.deepEqual(
      [out.results["relay:eu-1"][0], out.results["relay:india"][0], out.results["relay:india"][2]],
      [1, 0, "connection refused"],
    )
    let calls = 0
    globalThis.fetch = (async () => {
      if (calls++ > 0) throw new Error("offline")
      return new Response("ok")
    }) as typeof fetch // the internet drops during the run: nothing it saw counts
    const dropped = await cloudflareReport(
      { ...env(), NET_CHECK_URL: "https://net.example.test/" } as Env,
      await inventory(),
      tcp,
    )
    assert.deepEqual([dropped.netOk, Object.keys(dropped.results)], [false, []])
    globalThis.fetch = (async () => {
      throw new Error("offline")
    }) as typeof fetch // its own internet is down: no node is judged
    const down = await cloudflareReport(
      { ...env(), NET_CHECK_URL: "https://net.example.test/" } as Env,
      await inventory(),
      tcp,
    )
    assert.deepEqual([down.netOk, Object.keys(down.results)], [false, []])
  } finally {
    globalThis.fetch = real
    await setNodes(NODES)
  }
})

test("an edge is asked over TLS for the name it serves when EDGE_CHECK_URL is set; a relay is always a TCP connect", async () => {
  const edgeAt8443 = (id: string, name: string) => ({ ...node(id, "edge", name), tcp_port: 8443 }) // the inventory's port for an edge is its carrier port, not the HTTPS one
  await setNodes([
    node("eu-1", "relay", "Frankfurt"),
    edgeAt8443("eu-1", "Frankfurt"),
    edgeAt8443("us-west-1", "Oregon"),
  ])
  const tcpAsked: string[] = [],
    httpsAsked: string[] = []
  const tcp = async (host: string, port: number) => {
    tcpAsked.push(`${host}:${port}`)
  }
  const answers: Record<string, { status: number; body: string } | Error> = {
    "eu-1.node.example.test": { status: 200, body: "hello" },
    "us-west-1.node.example.test": { status: 200, body: "nope" },
  }
  const https: Https = async (address, port, host, path) => {
    httpsAsked.push(`${address}:${port} ${host}${path}`)
    const a = answers[address]
    if (a instanceof Error) throw a
    return a
  }
  const real = globalThis.fetch
  globalThis.fetch = (async () => new Response("ok")) as typeof fetch // the own-internet check
  const report = async (extra: Partial<Env>) => {
    tcpAsked.length = 0
    httpsAsked.length = 0
    return (
      await cloudflareReport(
        { ...env(), NET_CHECK_URL: "https://net.example.test/", ...extra } as Env,
        await inventory(),
        tcp,
        https,
      )
    ).results
  }
  try {
    const on = { EDGE_CHECK_URL: "https://tunnel.example.test/ready?x=1", EDGE_EXPECT: "hello" }
    let r = await report(on)
    assert.deepEqual(tcpAsked, ["eu-1.node.example.test:443"]) // the relay
    assert.deepEqual(httpsAsked.sort(), [
      "eu-1.node.example.test:443 tunnel.example.test/ready?x=1",
      "us-west-1.node.example.test:443 tunnel.example.test/ready?x=1",
    ])
    assert.deepEqual(
      [r["relay:eu-1"][0], r["edge:eu-1"][0], r["edge:us-west-1"][0], r["edge:us-west-1"][2]],
      [1, 1, 0, "unexpected content"],
    )
    answers["eu-1.node.example.test"] = { status: 503, body: "hello" }
    r = await report(on)
    assert.deepEqual([r["edge:eu-1"][0], r["edge:eu-1"][2]], [0, "status 503"])
    answers["eu-1.node.example.test"] = new Error("certificate is not valid for tunnel.example.test")
    r = await report(on)
    assert.deepEqual([r["edge:eu-1"][0], r["edge:eu-1"][2]], [0, "certificate is not valid for tunnel.example.test"])
    for (const extra of [{}, { EDGE_CHECK_URL: "http://tunnel.example.test/" }, { EDGE_CHECK_URL: "nonsense" }]) {
      // not configured, or not usable: every node is a TCP connect
      r = await report(extra)
      assert.deepEqual(
        [tcpAsked.sort(), httpsAsked.length, r["edge:eu-1"][0]],
        [["eu-1.node.example.test:443", "eu-1.node.example.test:8443", "us-west-1.node.example.test:8443"], 0, 1],
      )
    }
  } finally {
    globalThis.fetch = real
    await setNodes(NODES)
  }
})

test("parseResponse reads the status and body of an HTTP answer and refuses anything else", () => {
  assert.deepEqual(parseResponse("HTTP/1.0 200 OK\r\ncontent-type: text/plain\r\n\r\nhello"), {
    status: 200,
    body: "hello",
  })
  assert.deepEqual(parseResponse("HTTP/1.1 404 Not Found\r\n\r\n"), { status: 404, body: "" })
  assert.deepEqual(parseResponse("HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nhello"), { status: 200, body: "hello" })
  assert.equal(parseResponse(`HTTP/1.0 200 OK\r\n\r\n${"x".repeat(70_000)}`).body.length, 65_536)
  for (const bad of ["", "HTTP/1.0 200 OK", "garbage\r\n\r\nbody", "\x16\x03\x01"])
    assert.throws(() => parseResponse(bad), /not an HTTP answer/)
})

test("withNodes gives every registered device its own set of units and every node its own device:<id> unit", () => {
  const nodes = [node("eu", "relay", "Frankfurt"), node("us", "relay", "Oregon")]
  const base = {
    vantages: ["cloudflare"],
    components: [
      { id: "api", name: "API", note: "", units: [{ id: "api_health", vantage: "cloudflare", slowMs: 1 }] },
      {
        id: "relays",
        name: "Relays",
        note: "",
        units: [],
        nodes: { role: "relay" as const, vantage: "cloudflare", slowMs: 1 },
      },
      {
        id: "device_services",
        name: "Services",
        note: "",
        admin: true as const,
        units: [{ id: "exec", name: "Exec", vantage: "@device", slowMs: 1 }],
      },
      {
        id: "device_relays",
        name: "Relays",
        note: "",
        admin: true as const,
        units: [],
        nodes: { role: "relay" as const, vantage: "@device", slowMs: 1 },
      },
    ],
  }
  const cat = withNodes(base, nodes, ["eubox", "usbox"])
  assert.deepEqual(cat.vantages, ["cloudflare", "eubox", "usbox"])
  const units = Object.fromEntries(
    cat.components.flatMap((c) => c.units).map((u) => [u.id, [u.vantage, u.feed ?? "", u.device ?? ""]]),
  )
  assert.deepEqual(units, {
    api_health: ["cloudflare", "", ""],
    "relay:eu": ["cloudflare", "", ""],
    "relay:us": ["cloudflare", "", ""],
    "eubox:exec": ["eubox", "exec", "eubox"],
    "usbox:exec": ["usbox", "exec", "usbox"],
    "eubox:relay:eu": ["eubox", "", "eubox"],
    "eubox:relay:us": ["eubox", "", "eubox"],
    "usbox:relay:eu": ["usbox", "", "usbox"],
    "usbox:relay:us": ["usbox", "", "usbox"],
  })
  assert.deepEqual(
    withNodes(base, nodes, [])
      .components.flatMap((c) => c.units)
      .map((u) => u.id),
    ["api_health", "relay:eu", "relay:us"],
  ) // no device, no device unit
})

test("two devices run every check and keep separate results; a removed device leaves nothing behind", async () => {
  const keys = { device: "k-a", box2: "k-b" }
  await refreshDevices({ ...env(), PROBE_KEYS: JSON.stringify(keys) } as Env)
  await setNodes(QUORUM_NODES)
  await db.prepare("DELETE FROM reports").run()
  assert.deepEqual((await loadCatalog(db)).vantages, ["cloudflare", "box2", "device"])
  for (let i = 0; i < 6; i++) await minuteQ()
  // the same check fails on one device only: exec on box2, the relay check of eu-1 on device
  let q = await minuteQ()
  for (let i = 0; i < 3; i++) q = await minuteQ({ box2: ["exec"], device: ["device:relay:eu-1"] })
  assert.deepEqual([q.units["box2:exec"], q.units["device:exec"]], ["major", "operational"])
  assert.deepEqual([q.units["device:relay:eu-1"], q.units["box2:relay:eu-1"]], ["major", "operational"])
  const snap = await buildSnapshot(db, q.now)
  assert.deepEqual(
    snap.admin.checks
      .filter((c) => c.id.endsWith(":exec"))
      .map((c) => [c.device, c.state])
      .sort(),
    [
      ["box2", "major"],
      ["device", "operational"],
    ],
  )
  assert.deepEqual(snap.admin.vantages.map((v) => v.vantage).sort(), ["box2", "cloudflare", "device"])
  assert.ok(snap.public.components.every((c) => !c.id.startsWith("device_"))) // the public page is the Worker's alone
  // a report posted as box2 is stored under box2 and does not touch device's series
  const body = JSON.stringify({
    vantage: "box2",
    ts: Date.now(),
    net_ok: true,
    build: "t",
    results: [
      { unit: "exec", ok: true, ms: 5 },
      { unit: "device:exec", ok: true, ms: 5 },
    ],
  })
  const parsed = await verifyProbe(
    { ...env(), PROBE_KEYS: JSON.stringify(keys) } as Env,
    new Request("https://status.test/api/probe", {
      method: "POST",
      headers: { "x-status-signature": await sign("k-b", `box2\n${JSON.parse(body).ts}\n${body}`) },
      body,
    }),
    body,
    Date.now(),
  )
  assert.deepEqual(Object.keys((parsed as { results: Reported }).results), ["exec"]) // its own check names only
  await refreshDevices({ ...env(), PROBE_KEYS: "{not json" } as Env) // an unreadable secret keeps the last list
  assert.deepEqual((await loadCatalog(db)).vantages, ["cloudflare", "box2", "device"])
  // box2 is removed (its key is gone, status/tools/deploy.sh ran): its units, rows and state go, device's stay
  await refreshDevices({ ...env(), PROBE_KEYS: JSON.stringify({ device: "k-a" }) } as Env)
  q = await minuteQ()
  assert.equal(q.units["box2:exec"], undefined)
  assert.equal(await db.prepare("SELECT 1 AS x FROM unit_state WHERE unit LIKE 'box2:%'").first(), null)
  const after = await buildSnapshot(db, q.now)
  assert.ok(
    !after.admin.checks.some((c) => c.device === "box2") && !after.admin.vantages.some((v) => v.vantage === "box2"),
  )
  assert.equal(q.units["device:exec"], "operational")
  await refreshDevices(env())
  await setNodes(NODES)
})

test("a unit with no decision yet is 'new / collecting data' on its own row and never turns the page delayed; green after five passes", async () => {
  await setNodes(NODES)
  await db.prepare("DELETE FROM reports").run()
  for (let i = 0; i < 7; i++) await minuteQ()
  await setNodes([...NODES, node("ap-1", "relay", "Singapore")]) // enrolled in the panel
  const page = (q: Awaited<ReturnType<typeof minuteQ>>) =>
    overall({
      now: q.now,
      at: q.now,
      delayed: false,
      public: { components: q.comps, incidents: [], maintenance: [] },
    } as unknown as Payload)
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
const MAILENV = () =>
  ({
    ...env(),
    MAIL_HOST: "mail.example.test",
    MAIL_USER: "u",
    MAIL_KEY: "mk",
    MAIL_FROM: "status@example.test",
    ALERT_MAIL_TO: "owner@example.test",
    ALERTS_TOKEN: "read-secret",
  }) as Env
const aline = (i: number, over: object = {}) => ({
  id: `alert-${String(i).padStart(6, "0")}`,
  kind: "red",
  step: "exec_b_to_a",
  text: `canary-eu -> canary-us: step ${i} failed`,
  at: "2026-12-02T12:00:00Z",
  ...over,
})
async function postAlert(
  lines: unknown[],
  e: Env = MAILENV(),
  {
    key = "k-device",
    vantage = "device",
    ts = Date.now(),
    raw,
  }: { key?: string; vantage?: string; ts?: number; raw?: string } = {},
) {
  const body = raw ?? JSON.stringify({ vantage, ts, lines })
  return call(
    new Request("https://status.test/api/probe/alert", {
      method: "POST",
      body,
      headers: { "x-status-signature": await sign(key, `${vantage}\n${ts}\n${body}`) },
    }),
    e,
    ctx,
  )
}
const alertRows = async () => (await db.prepare("SELECT id FROM alerts ORDER BY seq").all<{ id: string }>()).results

test("two posts of one vantage in the same minute are merged, the later result of a unit wins; a no-internet post clears the minute", async () => {
  await db.prepare("DELETE FROM reports").run()
  const t = minute(Date.UTC(2026, 10, 25, 8, 0, 0))
  await saveReport(db, "device", t + 1_000, t + 1_000, true, "t", { api_health: [1, 10], api_read: [1, 10] }) // the checks
  await saveReport(db, "device", t + 30_000, t + 30_000, true, "t", { exec: [0, 20, "boom"], api_read: [0, 12] }) // the canary steps, 29 s later
  const row = await db
    .prepare("SELECT results, ts FROM reports WHERE vantage = 'device'")
    .first<{ results: string; ts: number }>()
  assert.deepEqual(JSON.parse(row!.results), { api_health: [1, 10], api_read: [0, 12], exec: [0, 20, "boom"] })
  assert.equal(row!.ts, t + 30_000)
  await saveReport(db, "device", t + 50_000, t + 50_000, false, "t", {})
  assert.deepEqual(await db.prepare("SELECT net_ok, results FROM reports WHERE vantage = 'device'").first(), {
    net_ok: 0,
    results: "{}",
  })
})

test("alerts: a bad signature, an unknown vantage, a stale post and an oversize body are refused and store nothing", async () => {
  await db.prepare("DELETE FROM alerts").run()
  assert.equal((await postAlert([aline(1)], MAILENV(), { key: "wrong" })).status, 401)
  assert.equal((await postAlert([aline(1)], MAILENV(), { key: "k-eu" })).status, 401) // another host's key
  assert.equal((await postAlert([aline(1)], MAILENV(), { vantage: "vantage-z", key: "k-device" })).status, 401)
  assert.equal((await postAlert([aline(1)], MAILENV(), { vantage: "cloudflare", key: "k-device" })).status, 401) // the Worker's own vantage has no key
  assert.equal((await postAlert([aline(1)], MAILENV(), { ts: Date.now() - 600_000 })).status, 401)
  const big = await postAlert([aline(1, { text: "x".repeat(300) })], MAILENV(), {
    raw: JSON.stringify({ vantage: "device", ts: Date.now(), lines: [], pad: "x".repeat(9000) }),
  })
  assert.equal(big.status, 413)
  assert.equal((await postAlert([], MAILENV())).status, 400)
  assert.equal(
    (
      await postAlert(
        Array.from({ length: 21 }, (_, i) => aline(i)),
        MAILENV(),
      )
    ).status,
    400,
  )
  assert.equal((await postAlert([aline(1)], MAILENV(), { raw: "not json" })).status, 401) // an unreadable body never reaches the lines
  // a signed alert post replayed against the probe endpoint is no heartbeat: it carries no net_ok
  const replay = JSON.stringify({ vantage: "device", ts: Date.now(), lines: [aline(1)] })
  const probe = new Request("https://status.test/api/probe", {
    method: "POST",
    body: replay,
    headers: { "x-status-signature": await sign("k-device", `device\n${JSON.parse(replay).ts}\n${replay}`) },
  })
  assert.equal((await call(probe, MAILENV(), ctx)).status, 401)
  assert.deepEqual(await alertRows(), [])
})

test("alerts: a line is stored once however often it is posted; it is not mailed by itself", async () => {
  await db.prepare("DELETE FROM alerts").run()
  await withMail(async (sent) => {
    for (let i = 0; i < 2; i++) {
      const out = (await (
        await postAlert([aline(1), aline(2, { kind: "recovered", step: "ssh_b_to_a" }), aline(1)])
      ).json()) as { accepted: string[] }
      assert.deepEqual(out.accepted, ["alert-000001", "alert-000002"]) // a duplicate is accepted so the device drops it from its spool
    }
    assert.equal(sent.length, 0)
  })
  assert.deepEqual(
    (await alertRows()).map((r) => r.id),
    ["alert-000001", "alert-000002"],
  )
})

test("alerts: a badly shaped line is rejected by itself, the rest of the post is kept", async () => {
  await db.prepare("DELETE FROM alerts").run()
  const bad = [
    aline(10, { kind: "weird" }),
    aline(11, { text: "two\nlines" }),
    aline(12, { text: "x".repeat(301) }),
    { id: "short" },
    "junk",
    aline(13, { at: "not a date" }),
  ]
  const res = await postAlert([...bad, aline(14)], { ...MAILENV(), ALERT_MAIL_TO: undefined } as Env)
  const out = (await res.json()) as { accepted: string[]; rejected: (string | null)[] }
  assert.deepEqual(out.accepted, ["alert-000014"])
  assert.equal(out.rejected.length, 6)
  assert.deepEqual(
    (await alertRows()).map((r) => r.id),
    ["alert-000014"],
  )
})

test("alerts: one vantage may add 120 new lines an hour; resending known lines is never limited", async () => {
  await db.prepare("DELETE FROM alerts").run()
  const e = { ...MAILENV(), ALERT_MAIL_TO: undefined } as Env
  for (let post = 0; post < 6; post++)
    assert.equal(
      (
        await postAlert(
          Array.from({ length: 20 }, (_, i) => aline(100 + post * 20 + i)),
          e,
        )
      ).status,
      200,
    )
  const over = await postAlert([aline(900)], e)
  assert.equal(over.status, 429)
  assert.equal(over.headers.get("retry-after"), "60")
  assert.equal((await postAlert([aline(100)], e)).status, 200) // already known: accepted again, not counted
  assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM alerts").first<{ n: number }>())!.n, 120)
  await db
    .prepare(
      "INSERT INTO alerts (vantage, id, kind, step, text, at, received) VALUES ('device', 'over-limit-1', 'red', 's', 't', 'a', ?)",
    )
    .bind(Date.now())
    .run() // 121 in the hour (two posts raced)
  assert.equal((await postAlert([aline(101), aline(102)], e)).status, 200) // a spool of known lines still drains
  assert.equal((await postAlert([{ id: "bad" }], e)).status, 200) // and an all-rejected post is answered, not rate-limited
  assert.equal((await postAlert([aline(901)], e)).status, 429)
})

test("alerts: the pull endpoint needs its own token, is absent without one, pages by seq, and the log stays bounded", async () => {
  await db.prepare("DELETE FROM alerts").run()
  const e = { ...MAILENV(), ALERT_MAIL_TO: undefined } as Env
  await postAlert([aline(1)], e) // a probe's own line is not handed out: its text comes from outside; the hub's lines are
  await db.batch(
    [1, 2, 3].map((n) =>
      db
        .prepare(
          "INSERT INTO alerts (vantage, id, kind, step, text, at, received) VALUES ('status', ?, 'red', 's', 't', 'a', ?)",
        )
        .bind(`hub-00000${n}`, Date.now()),
    ),
  )
  const pull = (query: string, token = "read-secret", ev = e) =>
    call(
      new Request(`https://status.test/api/alerts${query}`, { headers: { authorization: `Bearer ${token}` } }),
      ev,
      ctx,
    )
  assert.equal((await pull("", "read-secret", { ...e, ALERTS_TOKEN: undefined } as Env)).status, 404)
  assert.equal((await pull("", "wrong")).status, 401)
  assert.equal((await pull("", "admin-secret")).status, 401) // the admin token is not a read key
  assert.equal((await call(new Request("https://status.test/api/alerts"), e, ctx)).status, 401)
  const all = (await (await pull("")).json()) as {
    alerts: {
      seq: number
      id: string
      vantage: string
      kind: string
      step: string
      text: string
      at: string
      received: number
    }[]
    next: number
  }
  assert.deepEqual(
    all.alerts.map((a) => a.id),
    ["hub-000001", "hub-000002", "hub-000003"],
  )
  assert.equal(all.next, all.alerts[2].seq)
  assert.deepEqual(Object.keys(all.alerts[0]).sort(), [
    "at",
    "id",
    "kind",
    "received",
    "seq",
    "step",
    "text",
    "vantage",
  ])
  assert.equal((await pull("?after=Infinity&limit=NaN")).status, 200) // junk query values fall back to the defaults
  assert.equal(
    (await call(new Request("https://status.test/api/alerts", { headers: { authorization: "read-secret" } }), e, ctx))
      .status,
    401,
  ) // the Bearer scheme is required
  const rest = (await (await pull(`?after=${all.alerts[0].seq}&limit=1`)).json()) as {
    alerts: { id: string }[]
    next: number
  }
  assert.deepEqual(
    rest.alerts.map((a) => a.id),
    ["hub-000002"],
  )
  const none = (await (await pull(`?after=${all.next}`)).json()) as { alerts: unknown[]; next: number }
  assert.deepEqual([none.alerts.length, none.next], [0, all.next])
  // bounded: more than 1000 rows are cut to the newest 1000 by the next hourly prune
  const now = Date.now()
  await db.batch(
    Array.from({ length: 1100 }, (_, i) =>
      db
        .prepare(
          "INSERT INTO alerts (vantage, id, kind, step, text, at, received) VALUES ('device', ?, 'red', 's', 't', 'a', ?)",
        )
        .bind(`bulk-${String(i).padStart(5, "0")}`, now),
    ),
  )
  await db.prepare("DELETE FROM kv WHERE k = 'pruned_hour'").run() // the prune of this hour has not run yet
  await evaluate(db, now)
  assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM alerts").first<{ n: number }>())!.n, 1000)
  assert.equal(
    (await db.prepare("SELECT COUNT(*) AS n FROM alerts WHERE id = 'alert-000001'").first<{ n: number }>())!.n,
    0,
  ) // the oldest went
  await db.prepare("DELETE FROM alerts").run()
})

test("an admin write refreshes incident text but never makes old decisions look fresh", async () => {
  const old = Date.now() - 600_000
  await evaluate(db, old)
  await db.prepare("DELETE FROM kv WHERE k = 'uptime_minute'").run() // the real clock must not claim the minute for the fixed-date tests that follow
  await buildSnapshot(db, old)
  const r = await admin("/api/admin/incidents", { title: "Noted", body: "Looking.", components: ["api"] })
  assert.equal(r.status, 201)
  const res = (await (await call(new Request("https://status.test/api/page"), env())).json()) as {
    delayed: boolean
    at: number
  }
  assert.equal(res.at, old)
  assert.equal(res.delayed, true)
})

test("freshness is judged on the unrounded receipt time", async () => {
  const base = minute(Date.UTC(2026, 10, 19, 3, 0, 0))
  await db.prepare("DELETE FROM reports").run() // earlier tests post reports stamped with the real clock, which is later than this fixed date once the day has passed
  for (let i = 4; i >= 0; i--)
    for (const v of ["cloudflare"])
      await saveReport(db, v, base - i * 60_000 + 59_000, base - i * 60_000 + 59_000, true, "t", report(v))
  await evaluate(db, base + 59_000 + 170_000) // 170 s after the last receipt (a floored timestamp would read 229 s)
  const comps = (await buildSnapshot(db, base + 229_000)).public.components
  assert.equal(comps.find((c) => c.id === "api")!.state, "operational")
  await evaluate(db, base + 59_000 + 200_000)
  assert.equal(
    (await buildSnapshot(db, base + 260_000)).public.components.find((c) => c.id === "api")!.state,
    "delayed",
  )
})

test("probe posts: a replay is refused and a second post within 20 s is rate limited", async () => {
  await db.prepare("DELETE FROM reports WHERE vantage = 'device'").run()
  const first = await signed("device", "k-device", {})
  const copy = first.clone()
  assert.equal((await call(first, env())).status, 200)
  assert.equal((await call(copy, env())).status, 409) // the same signed body again
  const quick = await signed("device", "k-device", { ts: Date.now() + 1000 })
  assert.equal((await call(quick, env())).status, 429)
})

test("cron: a malformed CHECKS secret does not stop the decision, and a retried minute counts once", async () => {
  const e = { ...env(), NET_CHECK_URL: "http://127.0.0.1:9/", CHECKS: "{not json" } as Env
  const t = Date.UTC(2026, 10, 20, 4, 0, 10)
  await tick(e, t)
  const count = async () =>
    (
      await db
        .prepare(
          "SELECT SUM(up + degraded + down + delayed) AS n FROM uptime_day WHERE day = '2026-11-20' AND component = 'api'",
        )
        .first<{ n: number | null }>()
    )?.n ?? 0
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
  const day = (await db
    .prepare("SELECT up, degraded, down, delayed FROM uptime_day WHERE day = '2026-11-21' AND component = 'relays'")
    .first<{ up: number; degraded: number; down: number; delayed: number }>())!
  assert.equal(day.delayed, 12)
  assert.equal(day.up + day.down, 0)
  assert.equal(uptimeBar({ day: "d", ...day }), "unknown")
  assert.equal(uptimePercent([{ day: "d", ...day }]), null)
  assert.equal(uptimePercent([{ day: "d", up: 1400, degraded: 40, down: 0, delayed: 500 }]), 99.17)
  assert.equal(uptimePercent([{ day: "d", up: 600, degraded: 0, down: 0, delayed: 0 }]), null) // under a day measured: no percentage
})

test("subscribe: the daily quota is spent only by a confirmation mail that was sent", async () => {
  const mail = {
    ...env(),
    MAIL_HOST: "mail.example.test",
    MAIL_USER: "u",
    MAIL_KEY: "k",
    MAIL_FROM: "Status <s@example.test>",
    PUBLIC_ORIGIN: "https://status.test",
  } as Env
  const quota = async () =>
    Number((await db.prepare("SELECT v FROM kv WHERE k LIKE 'sub:%'").first<{ v: string }>())?.v ?? 0)
  const post = (email: string) =>
    call(new Request("https://status.test/api/subscribe", { method: "POST", body: JSON.stringify({ email }) }), mail)
  await withMail(
    async () => {
      assert.equal((await post("one@example.test")).status, 502)
      assert.equal(await quota(), 0)
    },
    { RCPT: "450 busy" },
  )
  await withMail(async () => {
    assert.equal((await post("two@example.test")).status, 200)
    assert.equal(await quota(), 1)
  })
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
  await db
    .prepare(
      "INSERT INTO reports (vantage, bucket, ts, probe_ts, net_ok, build, results) VALUES ('device', ?, ?, 1, 1, 'x', '{not json')",
    )
    .bind(minute(t), t)
    .run()
  await evaluate(db, t + 30_000)
  assert.equal(
    Number((await db.prepare("SELECT v FROM kv WHERE k = 'evaluated_at'").first<{ v: string }>())!.v),
    t + 30_000,
  )
})

test("replay: an exact copy is refused, but a clock that ran ahead and came back does not lock the probe out", async () => {
  const t = Date.UTC(2026, 10, 22, 7, 0, 0)
  await db.prepare("DELETE FROM reports").run() // earlier tests left newer reports for this probe host
  assert.equal(await admitProbe(db, "device", t, t + 90_000), "ok") // the probe's clock is 90 s fast
  await saveReport(db, "device", t, t + 90_000, true, "x", {})
  assert.equal(await admitProbe(db, "device", t + 30_000, t + 90_000), "replayed") // the same signed body again
  assert.equal(await admitProbe(db, "device", t + 60_000, t + 60_000), "ok") // corrected clock: older signed time, new data
})

test("two evaluations of the same minute at once count the uptime once", async () => {
  const t = Date.UTC(2026, 10, 23, 8, 0, 10)
  await Promise.all([evaluate(db, t), evaluate(db, t + 5000)])
  const n = (await db
    .prepare(
      "SELECT SUM(up + degraded + down + delayed) AS n FROM uptime_day WHERE day = '2026-11-23' AND component = 'api'",
    )
    .first<{ n: number }>())!.n
  assert.equal(n, 1)
})

test("a unit never seen before is not green on its first healthy sample", async () => {
  await db.prepare("DELETE FROM unit_state WHERE unit = 'api_read'").run()
  const t = Date.UTC(2026, 10, 24, 9, 0, 0)
  for (const v of ["device"]) await saveReport(db, v, t + 5_000, t + 5_000, true, "t", report(v))
  await evaluate(db, t + 10_000)
  assert.equal(
    (await db.prepare("SELECT state FROM unit_state WHERE unit = 'api_read'").first<{ state: string }>())!.state,
    "new",
  ) // not green, and "new / collecting data" rather than "delayed" (page banner)
})

test("subscribe: a failed send does not make the retry look like 'already sent'", async () => {
  const mail = {
    ...env(),
    MAIL_HOST: "mail.example.test",
    MAIL_USER: "u",
    MAIL_KEY: "k",
    MAIL_FROM: "S <s@example.test>",
    PUBLIC_ORIGIN: "https://status.test",
  } as Env
  const post = () =>
    call(
      new Request("https://status.test/api/subscribe", {
        method: "POST",
        body: JSON.stringify({ email: "retry@example.test" }),
      }),
      mail,
    )
  await withMail(async () => assert.equal((await post()).status, 502), { greeting: "" })
  await withMail(async (sent) => {
    assert.equal((await post()).status, 200)
    assert.equal(sent.length, 1) // the retry really sent the mail
  })
})

test("confirm and unsubscribe links only act on POST (a mailbox scanner's GET changes nothing)", async () => {
  await db
    .prepare(
      "INSERT OR REPLACE INTO subscribers (email, token, confirmed, created, last_mail) VALUES ('c@example.test', 'tok123', 0, 1, 0)",
    )
    .run()
  const get = await call(new Request("https://status.test/api/confirm?t=tok123"), env())
  assert.match(await get.text(), /<form method="post"/)
  assert.equal(
    (await db.prepare("SELECT confirmed FROM subscribers WHERE token = 'tok123'").first<{ confirmed: number }>())!
      .confirmed,
    0,
  )
  const form = new URLSearchParams({ t: "tok123" })
  const post = await call(new Request("https://status.test/api/confirm", { method: "POST", body: form }), env())
  assert.match(await post.text(), /You will get an email/)
  assert.equal(
    (await db.prepare("SELECT confirmed FROM subscribers WHERE token = 'tok123'").first<{ confirmed: number }>())!
      .confirmed,
    1,
  )
})

test("admin: publishing answers before any mail goes out, and a retried or doubled write makes one incident and one mail each; no token means closed", async () => {
  const mail = {
    ...env(),
    MAIL_HOST: "mail.example.test",
    MAIL_USER: "u",
    MAIL_KEY: "k",
    MAIL_FROM: "S <s@example.test>",
    PUBLIC_ORIGIN: "https://status.test",
  } as Env
  await db.batch(
    [
      "DELETE FROM subscribers",
      "DELETE FROM mail_queue",
      "INSERT INTO subscribers (email, token, confirmed, created) VALUES ('m@example.test', 'tokm', 1, 1), ('n@example.test', 'tokn', 1, 1), ('gone@example.test', 'tokg', 1, 1), ('waits@example.test', 'tokw', 0, 1)",
    ].map((x) => db.prepare(x)),
  )
  const post = (path: string, body: object, headers: Record<string, string>) =>
    call(
      new Request(`https://status.test/api/admin/incidents${path}`, {
        method: "POST",
        headers: { authorization: "Bearer admin-secret", "content-type": "application/json", ...headers },
        body: JSON.stringify(body),
      }),
      mail,
    )
  const create = (key: string) =>
    post("", { title: "Once", body: "One incident.", components: ["api"] }, { "idempotency-key": key })
  const queued = async () =>
    (
      await db
        .prepare("SELECT token, attempts, next_at FROM mail_queue ORDER BY token")
        .all<{ token: string; attempts: number; next_at: number }>()
    ).results
  const now = Date.now() + 1000
  const id = await withMail(async (sent) => {
    const twins = await Promise.all([create("key-0000001"), create("key-0000001")])
    const [a, b] = (await Promise.all(twins.map((r) => r.json()))) as { id: string }[]
    assert.equal(a.id, b.id)
    const again = (await (await create("key-0000001")).json()) as { id: string; replayed?: boolean }
    assert.deepEqual([again.id, again.replayed], [a.id, true])
    assert.equal(
      (await db.prepare("SELECT COUNT(*) AS n FROM incidents WHERE title = 'Once'").first<{ n: number }>())!.n,
      1,
    )
    assert.equal((await create("x")).status, 400)
    assert.equal(sent.length, 0)
    assert.deepEqual(
      (await queued()).map((q) => q.token),
      ["tokg", "tokm", "tokn"],
    )
    return a.id
  })
  await db.prepare("DELETE FROM subscribers WHERE token = 'tokg'").run() // unsubscribed before the mail went out
  // The mail server cannot be used: one error for all, and no mail loses a try.
  for (const refuse of [{ AUTH: "535 no" }, { MAIL: "550 not your sender" }] as Record<string, string>[])
    await withMail(async () => {
      await assert.rejects(deliverMails(mail, now), /^Error: mail server answered 5\d\d$/)
      assert.deepEqual(
        (await queued()).map((q) => [q.token, q.attempts, q.next_at]),
        [
          ["tokm", 0, now],
          ["tokn", 0, now],
        ],
      )
    }, refuse)
  // "Later" waits longer each time.
  await withMail(
    async () => {
      await assert.rejects(deliverMails(mail, now), /answered 450/)
      assert.deepEqual(
        (await queued()).map((q) => [q.attempts, q.next_at]),
        [
          [1, now + 120_000],
          [1, now + 120_000],
        ],
      )
      await deliverMails(mail, now + 60_000) // not due
    },
    { "DATA.": "450 daily limit" },
  )
  await withMail(async (sent) => {
    await Promise.all([deliverMails(mail, now + 120_001), deliverMails(mail, now + 120_002)]) // two rounds at once
    assert.deepEqual(sent.map((m) => m.to).sort(), ["m@example.test", "n@example.test"])
    assert.deepEqual(await queued(), [])
    // An update mails again.
    assert.equal(
      (await post(`/${id}/updates`, { body: "Fixed.", status: "resolved" }, { "idempotency-key": "key-0000002" }))
        .status,
      200,
    )
  })
  assert.equal(
    (
      (await (
        await post(`/${id}/updates`, { body: "Fixed.", status: "resolved" }, { "idempotency-key": "key-0000002" })
      ).json()) as { replayed?: boolean }
    ).replayed,
    true,
  ) // not "already resolved"
  assert.equal((await post(`/${id}/updates`, { body: "More.", status: "resolved" }, {})).status, 409)
  // A refusal of the sender at the recipient's step costs no mail. A database that fails while mails are noted: each mail still goes out once.
  await withMail(
    async () => {
      await assert.rejects(deliverMails(mail, now + 200_000), /answered 554/)
      assert.equal((await queued()).length, 2)
    },
    { RCPT: "554 5.7.1 relay access denied" },
  )
  let calls = 0
  const flaky = new Proxy(db, {
    get: (_, name) =>
      name !== "prepare"
        ? (db[name as keyof D1Database] as () => unknown).bind(db)
        : (sql: string) => {
            if (sql.startsWith("DELETE FROM mail_queue WHERE update_id") && ++calls <= 3) throw new Error("db busy") // one mail's note fails twice, the other's once
            return db.prepare(sql)
          },
  }) as D1Database
  await withMail(async (sent) => {
    await assert.rejects(deliverMails({ ...mail, DB: flaky }, now + 400_000), /db busy/)
    assert.equal(sent.length, 2)
    assert.equal((await queued()).length, 1)
  })
  // An address that does not exist is dropped without a problem.
  await withMail(
    async () => {
      await deliverMails(mail, now + 800_000)
      assert.deepEqual(await queued(), [])
    },
    { RCPT: "550 5.1.1 no such user" },
  )
  const closed = await call(
    new Request("https://status.test/api/admin/state", { headers: { authorization: "Bearer " } }),
    { ...env(), ADMIN_TOKEN: "" } as Env,
  )
  assert.equal(closed.status, 503)
  const multiline = await admin("/api/admin/incidents", { title: "two\nlines", body: "x", components: ["api"] })
  assert.equal(multiline.status, 400)
})

// ---- webhooks
const hook = (path: string, body: object) =>
  call(new Request(`https://status.test/api/webhook/${path}`, { method: "POST", body: JSON.stringify(body) }), env())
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
  return {
    calls,
    restore: () => {
      globalThis.fetch = real
    },
  }
}

test("webhook urls: https on a named public host only", () => {
  assert.ok(validUrl("https://hooks.example.test/x"))
  for (const bad of [
    "http://hooks.example.test/x",
    "https://127.0.0.1/x",
    "https://localhost/x",
    "https://user:pw@hooks.example.test/x",
    "https://[::1]/x",
    "https://intranet/x",
    "ftp://a.test/x",
    5,
    "x".repeat(600),
  ])
    assert.equal(validUrl(bad), null, String(bad))
})

test("webhook subscribe needs the challenge answered; deliveries are signed; retries back off; success clears the queue", async () => {
  const mode = { ok: false }
  const fake = fakeEndpoint(mode)
  try {
    const bad = await hook("subscribe", { url: "http://hooks.example.test/x" })
    assert.equal(bad.status, 400)
    const sub = (await (await hook("subscribe", { url: "https://hooks.example.test/x" })).json()) as {
      id: string
      secret: string
      unsubscribe_token: string
    }
    assert.match(sub.secret, /^whsec_[0-9a-f]{48}$/)
    assert.equal((await hook("subscribe", { url: "https://hooks.example.test/x" })).status, 409)
    // an incident: the first delivery is tried at once and fails (endpoint down)
    const t = Date.now()
    const created = await admin("/api/admin/incidents", {
      title: "Hook test",
      body: "Testing webhooks.",
      components: ["api"],
    })
    assert.equal(created.status, 201)
    const delivery = fake.calls.filter((c) => JSON.parse(String(c.init.body)).type === "incident.created")
    assert.equal(delivery.length, 1)
    const sent = delivery[0]
    const headers = sent.init.headers as Record<string, string>
    const [tPart, vPart] = headers["x-paperboat-signature"].split(",")
    const stamp = tPart.slice(2)
    assert.equal(vPart.slice(3), await sign(sub.secret, `${stamp}.${String(sent.init.body)}`)) // the receiver can verify the body
    let row = (await db
      .prepare("SELECT attempts, next_at FROM webhook_queue")
      .first<{ attempts: number; next_at: number }>())!
    assert.equal(row.attempts, 1)
    assert.ok(row.next_at >= t + BACKOFF_MS[0] - 5000 && row.next_at <= Date.now() + BACKOFF_MS[0])
    // not due yet: nothing is sent; due and still down: the next backoff step
    const before = fake.calls.length
    await deliverDue(env(), t + 30_000)
    assert.equal(fake.calls.length, before)
    await deliverDue(env(), row.next_at + 1)
    row = (await db
      .prepare("SELECT attempts, next_at FROM webhook_queue")
      .first<{ attempts: number; next_at: number }>())!
    assert.equal(row.attempts, 2)
    // the endpoint recovers: the same delivery id arrives and the queue empties
    mode.ok = true
    const firstId = (fake.calls[before].init.headers as Record<string, string>)["x-paperboat-delivery"]
    await deliverDue(env(), row.next_at + 1)
    assert.equal(
      (fake.calls[fake.calls.length - 1].init.headers as Record<string, string>)["x-paperboat-delivery"],
      firstId,
    )
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM webhook_queue").first<{ n: number }>())!.n, 0)
    // unsubscribe by token
    assert.equal((await hook("unsubscribe", { token: "0".repeat(32) })).status, 404)
    assert.equal((await hook("unsubscribe", { token: sub.unsubscribe_token })).status, 200)
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM webhooks").first<{ n: number }>())!.n, 0)
  } finally {
    fake.restore()
  }
})

test("a webhook that never answers is given up on after the last backoff step and removed after repeated give-ups", async () => {
  const mode = { ok: false }
  const fake = fakeEndpoint(mode)
  try {
    await hook("subscribe", { url: "https://dead.example.test/x" })
    let now = Date.now()
    for (let event = 0; event < MAX_ABANDONED; event++) {
      await admin("/api/admin/incidents", { title: `Dead ${event}`, body: "x", components: ["api"] })
      for (let step = 0; step <= BACKOFF_MS.length; step++) {
        now += 13 * 3600_000
        await deliverDue(env(), now)
      } // every retry becomes due
    }
    assert.equal(
      (await db
        .prepare("SELECT COUNT(*) AS n FROM webhooks WHERE url LIKE '%dead.example.test%'")
        .first<{ n: number }>())!.n,
      0,
    )
    assert.equal((await db.prepare("SELECT COUNT(*) AS n FROM webhook_queue").first<{ n: number }>())!.n, 0)
  } finally {
    fake.restore()
  }
})

test("a webhook endpoint that does not answer the challenge is refused and nothing is stored", async () => {
  const real = globalThis.fetch
  try {
    globalThis.fetch = (async () => new Response("no", { status: 200 })) as typeof fetch
    assert.equal((await hook("subscribe", { url: "https://silent.example.test/x" })).status, 422)
    assert.equal(
      (await db.prepare("SELECT COUNT(*) AS n FROM webhooks WHERE url LIKE '%silent%'").first<{ n: number }>())!.n,
      0,
    )
  } finally {
    globalThis.fetch = real
  }
})

test("prunes run once an hour; the page reads past days from the hourly copy and today's live, and drops a vantage silent for an hour", async () => {
  const t = Date.UTC(2027, 0, 10, 8, 0, 5)
  for (const stmt of [
    "DELETE FROM reports",
    "DELETE FROM uptime_day",
    "DELETE FROM kv WHERE k IN ('pruned_hour', 'uptime_past')",
  ])
    await db.prepare(stmt).run()
  const day = (d: string, up: number) =>
    db.prepare("INSERT OR REPLACE INTO uptime_day (component, day, up) VALUES ('api', ?, ?)").bind(d, up).run()
  await day("2027-01-09", 7)
  await day("2027-01-10", 1)
  await saveReport(db, "device", t, t, true, "b1", report("device"))
  const view = async (now: number) => {
    const snap = await buildSnapshot(db, now)
    return {
      days: snap.public.components.find((c) => c.id === "api")!.days.map((d) => [d.day, d.up]),
      last: snap.admin.vantages.find((v) => v.vantage === "device")!.last,
    }
  }
  assert.deepEqual(await view(t), {
    days: [
      ["2027-01-09", 7],
      ["2027-01-10", 1],
    ],
    last: t,
  })
  await day("2027-01-09", 8)
  await day("2027-01-10", 2)
  assert.deepEqual((await view(t + 60_000)).days, [
    ["2027-01-09", 7],
    ["2027-01-10", 2],
  ]) // same hour: the copy of the past, today from the table
  assert.deepEqual((await view(t + 3_600_000)).days, [
    ["2027-01-09", 8],
    ["2027-01-10", 2],
  ]) // next hour: read again
  assert.equal((await view(t + 3_700_000)).last, null) // silent for over an hour, pruned or not
  const stored = async () =>
    (await db.prepare("SELECT COUNT(*) AS n FROM reports WHERE ts = ?").bind(t).first<{ n: number }>())!.n
  await evaluate(db, t + 60_000) // prunes hour 8: the report is a minute old and stays
  await evaluate(db, t + 3_590_000)
  assert.equal(await stored(), 1)
  await evaluate(db, t + 3_700_000) // hour 9: over an hour old, deleted
  assert.equal(await stored(), 0)
})

test("each region has its own uptime: one down leaves the others up; a region gone leaves the page at once and its counts after 14 days", async () => {
  const ids = ["europe", "india", "us"]
  await setNodes(ids.map((id) => node(id, "relay", id))) // regions nobody named: the server sends the id
  for (const t of ["reports", "uptime_day", "unit_state"]) await db.prepare(`DELETE FROM ${t}`).run()
  await db.prepare("DELETE FROM kv WHERE k IN ('uptime_minute', 'uptime_past', 'pruned_hour')").run()
  const start = 20_000
  for (let i = start; i < start + 5; i++) await minuteOf(i)
  let cs: Awaited<ReturnType<typeof minuteOf>> = []
  for (let i = start + 5; i < start + 9; i++) cs = await minuteOf(i, { cloudflare: ["relay:india"] })
  const relays = cs.find((c) => c.id === "relays")!
  assert.equal(relays.state, "degraded")
  assert.deepEqual(
    relays.units.map((u) => [u.name, u.state]),
    [
      ["Europe", "operational"],
      ["India", "major"],
      ["US", "operational"],
    ],
  )
  const [europe, india] = relays.units
  assert.equal(europe.impact, undefined)
  assert.equal(india.impact, "Connections through India may fail. Direct connections still work.")
  assert.equal(india.since, T0 + (start + 7) * 60_000 + 5_000) // the third failed check
  const down = (u: typeof india) => u.days!.reduce((n, d) => n + d.down, 0)
  assert.deepEqual([down(europe), down(india)], [0, 2])

  const rows = async () =>
    (
      await db
        .prepare("SELECT DISTINCT component FROM uptime_day WHERE component LIKE '%:region:%' ORDER BY component")
        .all<{ component: string }>()
    ).results.map((r) => r.component.split(":")[2])
  await setNodes([node("europe", "relay", "Frankfurt"), node("us", "relay", "us"), node("ap", "relay", "ap")])
  cs = await minuteOf(start + 9)
  assert.deepEqual(
    cs.find((c) => c.id === "relays")!.units.map((u) => [u.name, u.state]),
    [
      ["Frankfurt", "operational"], // renamed in the admin panel: same region, same history
      ["US", "operational"],
      ["AP", "new"],
    ],
  )
  assert.equal(await db.prepare("SELECT 1 AS x FROM unit_state WHERE unit = 'relays:region:india'").first(), null)
  assert.deepEqual(await rows(), ["europe", "india", "us"]) // kept for now
  await minuteOf(start + 15 * 1440)
  assert.ok(!(await rows()).includes("india"))
  assert.ok((await rows()).includes("europe"))
  for (const t of ["reports", "uptime_day", "unit_state"]) await db.prepare(`DELETE FROM ${t}`).run()
  await db.prepare("DELETE FROM kv WHERE k IN ('uptime_minute', 'uptime_past', 'pruned_hour')").run()
  await setNodes(NODES)
})
