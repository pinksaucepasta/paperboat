// Browser check for F17-06: restart the machine's runtime with the inspector page open; the page notices, reconnects,
// keeps its rows without duplicates and shows the next request; then the tunnel is stopped and the page says so.
// usage: ORIGIN=<console origin> STATE=<playwright storage state of the owner> RESTART_CMD='<restarts the runtime on the machine>'
//        STOP_CMD='<pb tunnel delete <id> on the machine>' node check-tunnel-inspector-restart.mjs <tunnelId> <tunnelHost>
// ESM ignores NODE_PATH: PW_MODULE is the path of playwright-core's index.mjs when it is not installed next to this file.
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
import { execSync } from "node:child_process"
const [id, host] = process.argv.slice(2)
const origin = process.env.ORIGIN
const exe =
  process.env.PW_CHROMIUM ??
  `${process.env.HOME}/.cache/ms-playwright/chromium_headless_shell-1248/chrome-headless-shell-linux-arm64/chrome-headless-shell`
const browser = await chromium.launch({ executablePath: exe })
const page = await (await browser.newContext({ storageState: process.env.STATE })).newPage()
const steps = []
const pass = (step, ok, detail = "") => {
  steps.push(ok)
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const until = async (fn, ms = 60000) => {
  for (let t = 0; t < ms; t += 500) {
    const v = await page.evaluate(fn).catch(() => null)
    if (v) return v
    await page.waitForTimeout(500)
  }
  return null
}
const phase = () => document.querySelector("[data-inspector-phase]")?.getAttribute("data-inspector-phase")
const ids = () => [...document.querySelectorAll("[data-capture-id]")].map((r) => r.getAttribute("data-capture-id"))
const hit = (p) =>
  page.evaluate(
    ([h, p]) => fetch(`https://${h}${p}`, { mode: "no-cors", cache: "no-store" }).catch(() => {}),
    [host, p],
  )
let T0 = Date.now()
page.on("response", (r) => {
  if (r.url().includes("/api/v1/") && (r.status() >= 400 || r.url().includes("inspector")))
    console.log(
      `net +${Math.round((Date.now() - T0) / 1000)}s ${r.request().method()} ${r.url().split("/api/v1/")[1].slice(0, 70)} ${r.status()}`,
    )
})
await page.goto(`${origin}/tunnels/${id}/inspect`)
pass("page connects", !!(await until(() => !!document.querySelector("[data-inspector-phase]"), 40000)))
await page.waitForFunction(() => /^(on|off)$/.test(document.querySelector("[data-inspector-phase]")?.dataset.capture))
if ((await page.locator("[data-inspector-phase]").getAttribute("data-capture")) !== "on") {
  await page.getByRole("button", { name: "More for all requests" }).click()
  await page.getByRole("menuitemcheckbox", { name: "Capture" }).click()
  await page.keyboard.press("Escape")
}
await until(() => document.querySelector("[data-inspector-phase]")?.dataset.capture === "on")
const tag = `pbr-${Date.now()}`
await hit(`/${tag}/before`)
pass(
  "request before restart is listed",
  !!(await until(
    () => [...document.querySelectorAll("[data-capture-id]")].some((r) => r.textContent.includes("/before")),
    20000,
  )),
)
const before = await page.evaluate(ids)
await page.evaluate(() => {
  window.__ph = []
  setInterval(() => {
    const v =
      document.querySelector("[data-inspector-phase]")?.getAttribute("data-inspector-phase") ??
      document.querySelector("[data-inspector-state]")?.getAttribute("data-inspector-state") ??
      "none"
    if (window.__ph.at(-1) !== v) window.__ph.push(v)
  }, 100)
})
const t0 = Date.now()
T0 = t0
execSync(process.env.RESTART_CMD, { stdio: "inherit" })
pass("restart done", true, `${Date.now() - t0} ms`)
// Stay past two grant rotations (the page swaps its grants about every minute and the edge ends a channel whose grant was replaced).
await page.waitForTimeout(Math.max(0, 150000 - (Date.now() - t0)))
const back = await until(() => window.__ph.at(-1) === "ready", 120000)
pass(
  "page is Ready again, not Not allowed, 150 s after the restart",
  !!back,
  `phases ${JSON.stringify(await page.evaluate(() => window.__ph))}`,
)
let got = null
for (let i = 0; i < 20 && !got; i++) {
  await hit(`/${tag}/after${i}`)
  got = await until(
    () => [...document.querySelectorAll("[data-capture-id]")].some((r) => r.textContent.includes("/after")),
    3000,
  )
}
pass("a request after the restart arrives", !!got, `${Date.now() - t0} ms after restart began`)
const now = await page.evaluate(ids)
pass(
  "rows kept and no duplicates",
  new Set(now).size === now.length && before.every((x) => now.includes(x)),
  `${before.length} -> ${now.length}`,
)
execSync(process.env.STOP_CMD.replaceAll("<id>", id), { stdio: "inherit" })
const stop = await page.evaluate(async () => {
  const state = () => document.querySelector("[data-inspector-state]")?.getAttribute("data-inspector-state")
  const start = Date.now()
  let deniedAt = 0
  while (Date.now() - start < 90000) {
    if (state() === "Not allowed" && !deniedAt) deniedAt = Date.now()
    if (state() === "Tunnel ended")
      return { stopped: true, deniedMs: deniedAt ? Date.now() - deniedAt : 0, afterMs: Date.now() - start }
    await new Promise((r) => setTimeout(r, 100))
  }
  return { stopped: false, deniedMs: deniedAt ? Date.now() - deniedAt : 0, afterMs: 90000 }
})
pass("after pb tunnel delete the page says Tunnel ended", stop.stopped, `${stop.afterMs} ms after the stop`)
pass(
  "a refused grant after the stop does not show Not allowed for long",
  stop.deniedMs < 3000,
  `Not allowed shown ${stop.deniedMs} ms`,
)
await browser.close()
process.exit(steps.every(Boolean) ? 0 : 1)
