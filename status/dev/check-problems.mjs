// The /problems page in a real browser: opens it signed in, presses "Stop mails" and then "Mail again". A browser decides what Origin a form sends, so
// only this proves the button works; with `no-referrer` instead of the page's own referrer policy the same press must be refused.
// usage: PW_MODULE=<playwright-core index.mjs> PW_CHROMIUM=<chromium path> node dev/check-problems.mjs [screenshot dir]
import assert from "node:assert/strict"
import { mkdirSync, mkdtempSync, readFileSync } from "node:fs"
import { createServer } from "node:http"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { getPlatformProxy } from "wrangler"
import "../test/sockets.ts" // Node has no cloudflare:sockets: registered before the Worker's code is loaded

const { problemsRoute } = await import("../lib/api.ts")
const { tick } = await import("../lib/tick.ts")
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const shots = process.argv[2]
const { env, dispose } = await getPlatformProxy({ configPath: new URL("wrangler.jsonc", import.meta.url).pathname, persist: { path: mkdtempSync(join(tmpdir(), "status-page-")) } })
for (const sql of readFileSync(new URL("../schema.sql", import.meta.url), "utf8").replace(/^--.*$/gm, "").split(";").map((s) => s.trim()).filter(Boolean)) await env.DB.prepare(sql).run()

// Cloudflare Access: our own key signs the token its proxy would add, and the page fetches the key from here.
const pair = await crypto.subtle.generateKey({ name: "RSASSA-PKCS1-v1_5", modulusLength: 2048, publicExponent: new Uint8Array([1, 0, 1]), hash: "SHA-256" }, true, ["sign", "verify"])
const jwk = { ...(await crypto.subtle.exportKey("jwk", pair.publicKey)), kid: "k1" }, b64 = (v) => Buffer.from(v).toString("base64url")
const unsigned = `${b64(JSON.stringify({ alg: "RS256", kid: "k1" }))}.${b64(JSON.stringify({ iss: "https://team.cloudflareaccess.com", aud: ["aud-1"], exp: Date.now() / 1000 + 600, email: "owner@example.test" }))}`
const jwt = `${unsigned}.${b64(await crypto.subtle.sign("RSASSA-PKCS1-v1_5", pair.privateKey, Buffer.from(unsigned)))}`
globalThis.fetch = async () => Response.json({ keys: [jwk] })
const e = { DB: env.DB, PROBE_KEYS: "{}", ACCESS_TEAM: "team", ACCESS_AUD: "aud-1", GITHUB_WEBHOOK_SECRET: "x", HOST_KEYS: JSON.stringify(Object.fromEntries(["server", "db", "console", "deploy"].map((n) => [n, "k".repeat(40)]))) }

const now = Date.now(), put = (id, state) => env.DB.prepare("INSERT OR REPLACE INTO sources (id, seen, state) VALUES (?, ?, ?)").bind(id, now, JSON.stringify(state)).run()
await put("server", { usage: { cpu: 12, memory: 48, files: 2, disks: { "/": 61 } } })
await put("db", { usage: { cpu: 9, memory: 55, files: 1, disks: { "/": 34 } }, backup: { at: now, last: now - 3_600_000, problems: { backup_fresh: "The last full backup is 31 hours old." } } })
await put("console", { usage: { cpu: 4, memory: 37, files: 1, disks: { "/": 82 } } })
await put("github", { runs: { 1: { ok: false, name: "Nightly", at: now - 5_400_000, url: "https://github.example.test/run/1" } }, issues: {} })
await put("deploy", { result: "rolled_back", what: "server 1a2b3c", reason: "a check was red after the switch", at: now - 1_200_000 })
for (const t of [now - 300_000, now]) await tick(e, t)

let policy // replaces the page's referrer policy when set
const server = createServer(async (req, res) => {
  const body = Buffer.concat(await req.toArray())
  const answer = await problemsRoute(new Request(`http://${req.headers.host}${req.url}`, { method: req.method, headers: { ...req.headers, "cf-access-jwt-assertion": jwt }, ...(body.length ? { body } : {}) }), e)
  res.writeHead(answer.status, { ...Object.fromEntries(answer.headers), ...(policy && req.method === "GET" ? { "referrer-policy": policy } : {}) })
  res.end(Buffer.from(await answer.arrayBuffer()))
}).listen(0, "127.0.0.1")
await new Promise((r) => server.once("listening", r))
const url = `http://127.0.0.1:${server.address().port}/problems`

const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
try {
  const page = await browser.newPage({ viewport: { width: 1280, height: 800 } })
  const press = async (name) => { const [answer] = await Promise.all([page.waitForResponse((r) => r.request().method() === "POST"), page.getByRole("button", { name }).first().click()]); await page.waitForLoadState(); return answer.status() }
  const count = (name) => page.getByRole("button", { name }).count()
  await page.goto(url)
  const open = await count("Stop mails")
  assert.ok(open >= 3, `only ${open} problems on the page`)
  if (shots) {
    mkdirSync(shots, { recursive: true })
    await page.screenshot({ path: join(shots, "status-problems.png"), fullPage: true })
    await page.setViewportSize({ width: 390, height: 844 })
    await page.screenshot({ path: join(shots, "status-problems-phone.png"), fullPage: true })
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "the page scrolls sideways on a phone")
  }
  assert.equal(await press("Stop mails"), 303)
  assert.deepEqual([await count("Stop mails"), await count("Mail again")], [open - 1, 1])
  assert.equal(await press("Mail again"), 303)
  assert.equal(await count("Mail again"), 0)
  policy = "no-referrer"
  await page.goto(url)
  assert.equal(await press("Stop mails"), 403)
  console.log("PASS the problems page: Stop mails and Mail again work in a browser, and the check notices a wrong referrer policy")
} finally { await browser.close(); server.close(); await dispose() }
