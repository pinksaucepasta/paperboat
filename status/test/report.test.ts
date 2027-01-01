// The Worker's own failures reach GlitchTip once per streak, with no cause text, and the page still answers honestly.
import { after, before, beforeEach, test } from "node:test"
import assert from "node:assert/strict"
import { mkdtempSync, readFileSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { getPlatformProxy } from "wrangler"
import { handle } from "../lib/api.ts"
import { loadNodes, refreshNodes } from "../lib/nodes.ts"
import { armReporting, failureOver, framesOf, parseDsn, reportFailure } from "../lib/report.ts"
import { tick } from "../lib/tick.ts"
import type { Env } from "../lib/types.ts"

const DSN = "https://publickey@errors.example.test/7"
let db: D1Database
let dispose: () => Promise<void>
const env = (extra: Partial<Env> = {}) =>
  ({
    DB: db,
    PROBE_KEYS: JSON.stringify({ device: "k-device" }),
    ADMIN_TOKEN: "admin-secret",
    SENTRY_DSN: DSN,
    RELEASE: "abc123",
    ...extra,
  }) as Env
const realFetch = globalThis.fetch
let sent: { url: string; auth: string; body: string }[] = []
let other: (url: string) => Promise<Response>

before(async () => {
  const p = await getPlatformProxy<{ DB: D1Database }>({
    configPath: new URL("../wrangler.local.jsonc", import.meta.url).pathname,
    persist: { path: mkdtempSync(join(tmpdir(), "status-report-")) },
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
after(async () => {
  globalThis.fetch = realFetch
  await dispose?.()
})
beforeEach(async () => {
  sent = []
  await db.prepare("DELETE FROM kv").run()
  other = () => Promise.reject(new TypeError("fetch failed"))
  globalThis.fetch = (async (input: Request | URL | string, init?: RequestInit) => {
    const url = String(input)
    if (url.startsWith("https://errors.example.test/")) {
      sent.push({
        url,
        auth: String((init?.headers as Record<string, string>)["x-sentry-auth"]),
        body: String(init?.body),
      })
      return new Response("{}")
    }
    return other(url)
  }) as typeof fetch
  armReporting(env())
  for (const site of ["status-site", "status-api", "status-node-row", "status-cron-vantage", "status-evaluate"])
    await failureOver(site)
})

test("the DSN becomes a store URL and a key; anything else reports nothing", () => {
  assert.deepEqual(parseDsn(DSN), { url: "https://errors.example.test/api/7/store/", key: "publickey" })
  for (const bad of [
    undefined,
    "",
    "http://k@errors.example.test/7",
    "https://errors.example.test/7",
    "https://k@errors.example.test/x",
  ])
    assert.equal(parseDsn(bad), null)
})

test("one event per streak: the first failure is sent, the rest are not, a success re-arms it", async () => {
  for (let i = 0; i < 3; i++) await reportFailure("status-site", new Error("a"))
  assert.equal(sent.length, 1)
  await failureOver("status-site")
  await reportFailure("status-site", new Error("a"))
  assert.equal(sent.length, 2)
})

test("an event holds the site, the error type and frames, and no cause text, release aside", async () => {
  const secret = "https://token-ABC123@db.internal.example.test/private?key=hunter2"
  await reportFailure(
    "status-site",
    Object.assign(new TypeError(`fetch ${secret} failed`), { cause: new Error(secret) }),
  )
  assert.equal(sent.length, 1)
  const { url, auth, body } = sent[0]
  assert.equal(url, "https://errors.example.test/api/7/store/")
  assert.match(auth, /sentry_key=publickey/)
  assert.ok(!body.includes("hunter2") && !body.includes("token-ABC123") && !body.includes("db.internal"), body)
  const event = JSON.parse(body)
  assert.equal(event.release, "abc123")
  assert.deepEqual(event.tags, { site: "status-site", component: "status" })
  assert.equal(event.exception.values[0].type, "TypeError")
  assert.equal(event.exception.values[0].value, "status-site failed")
  assert.ok(
    event.exception.values[0].stacktrace.frames.some((f: { filename: string }) => f.filename === "report.test.ts"),
    "frames carry file:line",
  )
})

test("frames are oldest first with only the file's last path part", () => {
  const frames = framesOf(
    "Error: x\n    at inner (file:///opt/app/lib/a.ts:10:5)\n    at async outer (/opt/app/lib/b.ts?v=1:20:7)\n    at /opt/c.js:3:1",
  )
  assert.deepEqual(
    frames.map((f) => [f.function, f.filename, f.lineno]),
    [
      [undefined, "c.js", 3],
      ["outer", "b.ts", 20],
      ["inner", "a.ts", 10],
    ],
  )
})

test("without a DSN nothing is sent and nothing throws", async () => {
  armReporting(env({ SENTRY_DSN: undefined }))
  await reportFailure("status-site", new Error("a"))
  assert.equal(sent.length, 0)
})

test("a cron vantage that fails is reported once across minutes, and the tick still completes", async () => {
  other = () => Promise.resolve(new Response("ok"))
  const failingWrite = {
    prepare: (sql: string) => {
      if (/INTO reports/.test(sql)) throw new Error("db down")
      return db.prepare(sql)
    },
    batch: (s: D1PreparedStatement[]) => db.batch(s),
    exec: (q: string) => db.exec(q),
  } as unknown as D1Database
  const e = env({ NET_CHECK_URL: "https://net.example.test/", DB: failingWrite })
  await tick(e, Date.UTC(2026, 11, 15, 12, 0, 0))
  await tick(e, Date.UTC(2026, 11, 15, 12, 1, 0))
  const vantage = sent.filter((s) => JSON.parse(s.body).tags.site === "status-cron-vantage")
  assert.equal(vantage.length, 1)
})

test("a node inventory row that cannot be read is an empty list and one event", async () => {
  await db.prepare("INSERT INTO kv (k, v) VALUES ('nodes', ?)").bind("{not json").run()
  assert.deepEqual(await loadNodes(db), [])
  assert.deepEqual(await loadNodes(db), [])
  assert.equal(sent.filter((s) => JSON.parse(s.body).tags.site === "status-node-row").length, 1)
  // the next inventory fetch rewrites the row and ends the streak
  other = () => Promise.resolve(Response.json({ data: { nodes: [] } }))
  await refreshNodes(env({ STATUS_NODES_URL: "https://server.example.test/nodes", STATUS_NODES_TOKEN: "t" }))
  await db.prepare("UPDATE kv SET v = '{not json' WHERE k = 'nodes'").run()
  await loadNodes(db)
  assert.equal(sent.filter((s) => JSON.parse(s.body).tags.site === "status-node-row").length, 2)
})

test("an exception in the API is a 500 'internal error' and at most one event per ten minutes", async () => {
  const waited: Promise<unknown>[] = []
  const ctx = { waitUntil: (p: Promise<unknown>) => void waited.push(p) }
  for (let i = 0; i < 3; i++) {
    const request = new Request("https://status.example.test/api/page")
    Object.defineProperty(request, "url", {
      get() {
        throw new Error("secret-url-text")
      },
    })
    const res = await handle(request, env(), ctx)
    assert.equal(res.status, 500)
    assert.deepEqual(await res.json(), { error: "internal error" })
  }
  await Promise.all(waited)
  const events = sent.filter((s) => JSON.parse(s.body).tags.site === "status-api")
  assert.equal(events.length, 1)
  assert.ok(!events[0].body.includes("secret-url-text"))
})

test("a loop of 200 identical failures sends one event, in memory and through the database streak alike", async () => {
  for (let i = 0; i < 200; i++) await reportFailure("status-site", new Error("a"))
  assert.equal(sent.length, 1)
  // an isolate that does not know the streak is stopped by the row another isolate wrote in D1
  await db.prepare("INSERT INTO kv (k, v) VALUES ('failing:status-api', ?)").bind(String(Date.now())).run()
  for (let i = 0; i < 200; i++) await reportFailure("status-api", new Error("a"), { rearmMs: 10 * 60_000 })
  assert.equal(sent.filter((s) => JSON.parse(s.body).tags.site === "status-api").length, 0)
})

test("what this isolate remembers is trusted for a minute only: another isolate may have ended the streak", async () => {
  await reportFailure("status-site", new Error("a"))
  await db.prepare("DELETE FROM kv WHERE k = 'failing:status-site'").run() // another isolate saw the site work
  await reportFailure("status-site", new Error("a"))
  assert.equal(sent.length, 1)
  const real = Date.now
  Date.now = () => real() + 61_000
  try {
    await reportFailure("status-site", new Error("a"))
  } finally {
    Date.now = real
  }
  assert.equal(sent.length, 2)
})
