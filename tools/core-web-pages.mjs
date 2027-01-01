// Signs up on a new core server as its owner does and opens every page of the console and the admin panel against it
// (tools/test-web-images.sh). The console's pages are swept by console/scripts/check-all-pages.js; on both, nothing of the
// hosted service may show and no request may end in a server error.
//
// usage: LINK=<admin link> CONSOLE=<origin> ADMIN=<origin> PW_MODULE=<playwright-core> node core-web-pages.mjs
import { createHmac } from "node:crypto"
import { readFileSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { LINK, CONSOLE, ADMIN } = process.env
const sweep = readFileSync(new URL("../console/scripts/check-all-pages.js", import.meta.url), "utf8")
const email = "owner@example.test"
const password = "core web correct horse battery"
const hosted = /\b(Stripe|Billing|Upgrade|subscriptions?|invoices?|WorkOS)\b/i
const findings = []
const tracker = "https://errors.example.test:9443/**"

/** The six digits of an authenticator for this base32 secret, now (RFC 6238). */
function totp(secret) {
  const bits = [...secret.replace(/=+$/, "")].map((c) => "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567".indexOf(c).toString(2).padStart(5, "0")).join("")
  const key = Buffer.from(bits.match(/.{8}/g).map((b) => parseInt(b, 2)))
  const counter = Buffer.alloc(8)
  counter.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000)))
  const mac = createHmac("sha1", key).update(counter).digest()
  return String((mac.readUInt32BE(mac[19] & 15) & 0x7fffffff) % 1e6).padStart(6, "0")
}

/** Pages open and move on while everything this browser reported to the error tracker waits for an answer that never comes. */
async function silentTracker(page, app, origin, paths) {
  let waiting = 0
  await page.context().unroute(tracker)
  await page.context().route(tracker, () => { waiting++ })
  for (const path of paths) {
    const start = Date.now()
    await page.goto(origin + path, { timeout: 15000 })
    // Open: the page names itself (a title, or its entry in the header's path) and no placeholder is left.
    await page.waitForFunction(() => [...document.querySelectorAll("h1, header [aria-current=page]")].some((h) => h.offsetParent)
      && !document.querySelector("main [data-slot=skeleton]"), null, { timeout: 15000 })
    console.log(`${app} ${path}: open after ${Date.now() - start} ms with a silent error tracker`)
    await page.evaluate(() => { setTimeout(() => { throw new Error("silent tracker check") }) })
    await page.waitForTimeout(1000)
  }
  if (!waiting) findings.push(`${app}: the browser reported nothing, so the silent tracker proved nothing`)
}

/** A write from the page itself, as the app's own code makes it: same origin, the app's relay, its cookies. */
async function post(page, path, body) {
  const answer = await page.evaluate(async ([path, body]) => {
    const response = await fetch(path, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) })
    return { status: response.status, text: await response.text() }
  }, [path, body])
  if (answer.status >= 300) throw new Error(`POST ${path}: ${answer.status} ${answer.text.slice(0, 200)}`)
  return answer.text ? JSON.parse(answer.text).data : {}
}

function watch(page, app) {
  page.on("pageerror", (e) => findings.push(`${app} ${new URL(page.url()).pathname}: uncaught ${e.message.slice(0, 160)}`))
  page.on("response", (r) => {
    if (r.status() >= 500) findings.push(`${app} ${new URL(page.url()).pathname}: ${r.status()} from ${new URL(r.url()).pathname}`)
  })
}

async function read(page, app) {
  await page.waitForLoadState("networkidle").catch(() => {})
  const text = await page.locator("body").innerText()
  const path = new URL(page.url()).pathname
  const word = text.match(hosted)
  // A page asked for by its address that this server lacks says so; its own title may name it.
  if (word && !text.includes("This server does not have this")) findings.push(`${app} ${path}: shows "${word[0]}", which is the hosted service's`)
  if (/Something went wrong|Application error|This page could not be found|Page not found/i.test(text)) findings.push(`${app} ${path}: shows an error page`)
  return text
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
try {
  const admin = await (await browser.newContext()).newPage()
  await admin.context().route(tracker, (route) => route.abort()) // or no page's network would ever be idle
  await admin.goto(ADMIN + "/login")
  const token = new URL(LINK).hash.slice("#token=".length)
  await post(admin, "/api/v1/auth/links/use", { token, name: "Owner", password })
  const { secret } = await post(admin, "/api/v1/operator/mfa/enroll", {})
  const { recovery_codes: recovery } = await post(admin, "/api/v1/operator/mfa/enroll/confirm", { code: totp(secret) })

  const console_ = await (await browser.newContext({ viewport: { width: 1280, height: 900 } })).newPage()
  await console_.context().route(tracker, (route) => route.abort())
  await console_.goto(CONSOLE + "/login")
  await post(console_, "/api/v1/auth/password/sign-in", { email, password })
  await post(console_, "/api/v1/auth/second-factor/verify", { code: recovery[0] })

  watch(admin, "admin")
  watch(console_, "console")
  await admin.goto(ADMIN + "/")
  await read(admin, "admin")
  const links = await admin.locator("[data-slot^=sidebar] a[href^='/']").evaluateAll((as) => as.map((a) => a.getAttribute("href")))
  const pages = [...new Set(links)]
  if (pages.length < 6) findings.push(`admin: only ${pages.length} pages in the menu (signed in?) at ${admin.url()}`)
  for (const path of pages) {
    await admin.goto(ADMIN + path)
    await read(admin, "admin")
  }

  await console_.goto(CONSOLE + "/")
  await console_.waitForLoadState("networkidle").catch(() => {})
  const swept = await console_.evaluate(sweep)
  for (const f of swept) findings.push(`console ${f.route}: ${f.kind} (${f.detail})`)
  const routes = await console_.evaluate(() => window.__checkSteps.filter((s) => s.step.startsWith("visited ")).map((s) => s.step.slice(8)))
  if (routes.length < 10) findings.push(`console: only ${routes.length} pages opened`)
  for (const path of routes) {
    await console_.goto(CONSOLE + path)
    await read(console_, "console")
  }
  await silentTracker(await admin.context().newPage(), "admin", ADMIN, pages.slice(0, 3))
  await silentTracker(await console_.context().newPage(), "console", CONSOLE, routes.slice(0, 3))
  console.log(`opened ${pages.length} admin and ${routes.length} console pages`)
} catch (error) {
  findings.push(`the check stopped: ${String(error.message).split("\n")[0]}`)
} finally {
  await browser.close()
}
for (const f of [...new Set(findings)]) console.log(`FAIL  ${f.replace(/[^\s@"]+@[^\s@"]+/g, "<email>")}`)
process.exit(findings.length ? 1 : 0)
