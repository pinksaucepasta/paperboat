// Runs a paste-in console check (console/scripts/check-*.js) in headless Chromium signed in with a stored session and
// prints PASS/FAIL per step; exits 1 when a step failed.
// usage: ORIGIN=<console origin> STATE=<playwright storage state of the owner> PW_CHROMIUM=<chromium path> [PW_MODULE=<playwright-core index.mjs>] \
//        node run-console-check.mjs <check.js> [page path] ['{"__global":"value"}']
import { readFileSync } from "node:fs"
import { basename } from "node:path"

// ESM ignores NODE_PATH: PW_MODULE is the path of playwright-core's index.mjs when it is not installed next to this file.
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")

const origin = process.env.ORIGIN
const [script, path = "/", globals = "{}"] = process.argv.slice(2)
// PW_CHANNEL (chrome, msedge) runs the check in the browser installed on that machine instead of a downloaded Chromium.
const browser = await chromium.launch(
  process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : { channel: process.env.PW_CHANNEL },
)
const page = await (await browser.newContext({ storageState: process.env.STATE })).newPage()
await page.goto(origin + path)
await page.waitForLoadState("networkidle").catch(() => {})
await page.waitForTimeout(4000)
// CHECK_GLOBALS: globals that must not show in the process list (a vault password)
await page.evaluate((g) => Object.assign(window, g), {
  ...JSON.parse(globals),
  ...JSON.parse(process.env.CHECK_GLOBALS ?? "{}"),
})
const steps = await page.evaluate(readFileSync(script, "utf8"))
// SHOTS: a picture of the checked page, wide and at a phone's width
if (process.env.SHOTS)
  for (const width of [1280, 360]) {
    await page.setViewportSize({ width, height: 800 })
    const name = `${process.env.SHOTS}/${basename(script, ".js")}-${width}.png`
    await page.screenshot({ path: name, fullPage: true })
  }
let failed = 0
for (const s of steps ?? []) {
  if (!s.ok) failed++
  console.log(`${s.ok ? "PASS" : "FAIL"}  ${s.step}${s.detail ? `  (${s.detail})` : ""}`)
}
console.log(`${(steps ?? []).length - failed}/${(steps ?? []).length} passed`)
await browser.close()
process.exit(failed || !steps?.length ? 1 : 0)
