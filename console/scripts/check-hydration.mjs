// Browser check: every page renders the same on the server and in the browser. Each page is opened by its
// address in a zone and language other than the server's; React reports a difference as an error (418, 423 or
// 425 in a built console, a sentence in next dev). The server's HTML must also hold no "… ago" text.
//
// Run against a console with scripts/pages-stub.mjs behind it:
//   PW_MODULE=<playwright-core/index.mjs> [PW_CHROMIUM=<chrome>] ORIGIN=http://127.0.0.1:3171 node scripts/check-hydration.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const paths = [
  "/",
  "/machines/m1",
  "/machines/m1/files",
  "/terminals",
  "/logs",
  "/billing",
  "/usage",
  "/network/domains",
  "/access",
  "/account",
]
const mismatch = /Hydration failed|didn't match|children with the same key|React error #(418|423|425)/i
const relative = /(Last seen [^<"]*ago|\b\d+ (seconds?|minutes?|hours?|days?) ago)/

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
const context = await browser.newContext({ timezoneId: "Pacific/Auckland", locale: "de-DE" })
const url = new URL(origin)
await context.addCookies(
  Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([name, value]) => ({
    name,
    value,
    domain: url.hostname,
    path: "/",
  })),
)
let failed = 0
await Promise.all(
  paths.map(async (path) => {
    const page = await context.newPage()
    const errors = []
    page.on("pageerror", (error) => errors.push(error.message))
    page.on("console", (message) => message.type() === "error" && errors.push(message.text()))
    const response = await page.goto(origin + path)
    const ago = (await response.text()).match(relative)?.[0]
    await page.waitForTimeout(3000)
    const found = errors.filter((error) => mismatch.test(error))
    const problem = response.status() !== 200 ? `status ${response.status()}` : (ago ?? found[0])
    if (problem) failed++
    console.log(`${problem ? "FAIL" : "PASS"}  ${path}${problem ? `  ${problem.slice(0, 200)}` : ""}`)
    await page.close()
  }),
)
await browser.close()
process.exit(failed ? 1 : 0)
