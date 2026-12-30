// The terminal page's tabs, against scripts/pages-stub.mjs (its header says how to start the stub and the console): the
// strip is under the breadcrumb, "+" shows a new terminal on the same machine before the server has answered, the arrow
// (and a right click or long press on "+") offers every machine, a tab has its own menu, and the keyboard walks it all.
// The stub has no machine behind it, so no terminal here reaches "attached"; that is check-terminal-rows.mjs.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-terminal-tabs.mjs
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.env.OUT
if (out) mkdirSync(out, { recursive: true })
const startMs = 1500 // how long the stubbed server takes to start a shell
let failed = 0
const pass = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${ok || !detail ? "" : `  (${detail})`}`)
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
async function run(name, options) {
  const context = await browser.newContext(options)
  context.setDefaultTimeout(8000)
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([key, value]) => ({
      name: key,
      value,
      url: origin,
    })),
  )
  const starts = []
  let refuse = false
  await context.route(/\/api\/v1\/machines\/[^/]+\/terminal-sessions/, async (route) => {
    if (route.request().method() !== "POST" || route.request().url().includes("/close")) return route.continue()
    starts.push({
      machine: route
        .request()
        .url()
        .match(/machines\/([^/]+)/)[1],
      key: route.request().headers()["idempotency-key"],
    })
    await new Promise((resolve) => setTimeout(resolve, startMs))
    if (refuse)
      return route.fulfill({
        status: 503,
        json: { error: { code: "machine_unavailable", message: "The machine did not answer." } },
      })
    return route.continue()
  })
  const page = await context.newPage()
  const errors = []
  page.on("pageerror", (error) => errors.push(error.message))
  const shot = (what) => out && page.screenshot({ path: `${out}/${name}-${what}.png` })
  const tabs = page.getByRole("tab")
  const selected = page.getByRole("tab", { selected: true })
  const plus = page.getByRole("button", { name: "New terminal", exact: true })
  const arrow = page.getByRole("button", { name: "Choose a machine" })
  const machines = page.getByRole("option")
  const path = () => new URL(page.url()).pathname
  const step = async (what, test) => {
    try {
      const result = await test()
      pass(`${name} / ${what}`, result === undefined || result === true, typeof result === "string" ? result : "")
    } catch (error) {
      pass(`${name} / ${what}`, false, error.message.split("\n")[0])
      await shot(`failed-${failed}`)
      await page.keyboard.press("Escape")
    }
  }

  await page.goto(`${origin}/terminals/term_1`)
  await page.getByRole("tab", { name: "api server" }).waitFor()
  await page.locator(".terminal-host textarea").first().waitFor({ state: "attached" })
  await step("the strip is under the breadcrumb", async () => {
    const [bar, strip] = await Promise.all([
      page.locator("header").first().boundingBox(),
      page.getByRole("tablist").boundingBox(),
    ])
    return strip.y >= bar.y + bar.height || `strip at ${strip.y}, bar ends at ${bar.y + bar.height}`
  })
  await step("+ shows the new terminal at once, before the shell has started", async () => {
    // Timed inside the page, from the click to a selected second tab with a terminal that takes keys.
    const waited = await page.evaluate(async () => {
      const began = performance.now()
      document.querySelector('button[aria-label="New terminal"]').click()
      for (;;) {
        const tab = [...document.querySelectorAll('[role="tab"]')]
        const panel = [...document.querySelectorAll('[role="tabpanel"]')].find((entry) => !entry.inert)
        if (tab.length === 2 && tab[1].ariaSelected === "true" && panel.querySelector(".terminal-host textarea"))
          return performance.now() - began
        if (performance.now() - began > 10000) return Infinity
        await new Promise((resolve) => requestAnimationFrame(resolve))
      }
    })
    console.log(
      `      ${name}: ${Math.round(waited)} ms from the click to a terminal that takes keys; the server took ${startMs} ms`,
    )
    return waited < startMs / 2 || `${Math.round(waited)} ms`
  })
  await shot("starting")
  await step("the address becomes the new terminal's when it has started", async () => {
    await page.waitForURL(/\/terminals\/term_new/)
    return starts.length === 1 && starts[0].machine === "m1" ? true : JSON.stringify(starts)
  })
  await step("the first tab kept its terminal", async () => {
    await tabs.first().click()
    await page.waitForURL(/\/terminals\/term_1$/)
    return (await page.locator(".terminal-host").count()) === 2
  })
  await step("the arrow offers the machines, ready ones first, the offline one unavailable", async () => {
    await arrow.click()
    await machines.first().waitFor()
    const rows = await machines.evaluateAll((list) =>
      list.map((row) => [row.querySelector("span[title]").title, row.ariaDisabled === "true"]),
    )
    await shot("machines")
    return (
      JSON.stringify(rows) ===
        '[["homelab",false],["macbook",false],["container-20261226t005315z",false],["old-thinkpad",true]]' ||
      JSON.stringify(rows)
    )
  })
  await step("choosing a machine opens a terminal on it in a new tab", async () => {
    await machines.filter({ hasText: "container-20261226t005315z" }).click()
    await page.waitForURL(/\/terminals\/term_new/)
    await page.locator("header").getByText("container-20261226t005315z").first().waitFor({ state: "attached" })
    return (await tabs.count()) === 3 && starts.at(-1).machine === "machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272"
  })
  await step("tabs on several machines say which one", async () =>
    (await selected.innerText()).includes("container-20261226t005315z"),
  )
  await step("the shown tab is whole, with its close button", async () => {
    const strip = await page.getByRole("tablist").boundingBox()
    const close = await page
      .getByRole("button", { name: /^Close .* tab$/ })
      .last()
      .boundingBox()
    return (
      close.x + close.width <= strip.x + strip.width + 1 ||
      `ends at ${close.x + close.width}, the strip at ${strip.x + strip.width}`
    )
  })
  await shot("tabs")
  if (options.hasTouch) {
    await step("a long press on + opens the same menu and starts nothing", async () => {
      const before = starts.length
      const box = await plus.boundingBox()
      const touch = await context.newCDPSession(page)
      await touch.send("Input.dispatchTouchEvent", {
        type: "touchStart",
        touchPoints: [{ x: box.x + box.width / 2, y: box.y + box.height / 2 }],
      })
      await machines.first().waitFor()
      await touch.send("Input.dispatchTouchEvent", { type: "touchEnd", touchPoints: [] })
      await page.waitForTimeout(400)
      const open = await machines.first().isVisible()
      await page.keyboard.press("Escape")
      return (open && starts.length === before) || `open ${open}, started ${starts.length - before}`
    })
  } else {
    await step("a right click on + opens the same menu", async () => {
      await plus.click({ button: "right" })
      await machines.first().waitFor()
      await page.keyboard.press("Escape")
      await machines.first().waitFor({ state: "detached" })
    })
    await step("the arrow keys, Home and End walk the tabs", async () => {
      await selected.focus()
      await page.keyboard.press("ArrowRight") // from the last round to the first
      const first = await tabs.first().evaluate((tab) => tab.ariaSelected === "true" && tab === document.activeElement)
      await page.keyboard.press("End")
      const last = await tabs.last().evaluate((tab) => tab.ariaSelected === "true" && tab === document.activeElement)
      return (first && last) || `first ${first}, last ${last}`
    })
    await step("the machine menu works from the keyboard alone", async () => {
      const before = await tabs.count()
      await arrow.focus()
      await page.keyboard.press("Enter")
      await machines.first().waitFor()
      await page.waitForFunction(() => document.activeElement?.closest('[role="dialog"]')) // the menu takes the keyboard a frame after it shows
      await page.keyboard.press("ArrowDown")
      await page.keyboard.press("Enter")
      await page.waitForFunction((count) => document.querySelectorAll('[role="tab"]').length === count, before + 1)
      return starts.at(-1).machine === "m2" || starts.at(-1).machine
    })
    await step("the keyboard is in the new terminal", () =>
      page
        .waitForFunction(() =>
          document.activeElement?.matches('[role="tabpanel"]:not([inert]) .terminal-host textarea'),
        )
        .then(() => true),
    )
    await step("Delete closes the tab and stays in the strip", async () => {
      const before = await tabs.count()
      await selected.focus()
      await page.keyboard.press("Delete")
      await page.waitForFunction((count) => document.querySelectorAll('[role="tab"]').length === count, before - 1)
      return page.evaluate(() => document.activeElement?.ariaSelected === "true")
    })
  }
  await step("a tab's menu opens a terminal on its machine and closes the others", async () => {
    const before = await tabs.count()
    const menu = async (item) => {
      if (options.hasTouch) await tabs.first().dispatchEvent("contextmenu", { bubbles: true, clientX: 60, clientY: 70 })
      else await tabs.first().click({ button: "right" })
      await page.getByRole("menuitem").first().waitFor()
      if (item.includes("homelab")) await shot("tab-menu")
      await page.getByRole("menuitem", { name: item }).click()
      await page.getByRole("menuitem").first().waitFor({ state: "detached" })
    }
    await menu("New terminal on homelab")
    const added = (await tabs.count()) === before + 1 && starts.at(-1).machine === "m1"
    await menu("Close other tabs")
    return (added && (await tabs.count()) === 1) || `added ${added}, left ${await tabs.count()}`
  })
  await step("a refused start says so in its tab, and Try again asks again", async () => {
    refuse = true
    await plus.click()
    await page.getByText("Couldn’t start a shell on homelab").waitFor()
    await shot("refused")
    refuse = false
    await page.getByRole("button", { name: "Retry" }).click()
    await page.waitForURL(/\/terminals\/term_new/)
    return starts.at(-1).key !== starts.at(-2).key
  })
  await step("nothing is wider than the page", async () => {
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    return wide <= 0 || `${wide}px`
  })
  await step("/terminals/new is a terminal at once too", async () => {
    const from = starts.length
    await page.goto(`${origin}/terminals/new?machine=m1&workspace=personal`)
    await page.locator('[role="tabpanel"]:not([inert]) .terminal-host textarea').waitFor({ state: "attached" })
    const early = path() === "/terminals/new"
    await page.waitForURL(/\/terminals\/term_new/)
    return (early && starts.length === from + 1) || `early ${early}, started ${starts.length - from}`
  })
  pass(`${name} / no script errors`, errors.length === 0, errors[0])
  await context.close()
}
const phone = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, hasTouch: true, isMobile: true }
await Promise.all([
  run("desktop", { viewport: { width: 1440, height: 900 } }),
  run("desktop-dark", { viewport: { width: 1440, height: 900 }, colorScheme: "dark" }),
  run("phone", phone),
  run("phone-dark", { ...phone, colorScheme: "dark" }),
])
async function checkReloadOnUpdate() {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } })
  context.setDefaultTimeout(15000)
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([key, value]) => ({
      name: key,
      value,
      url: origin,
    })),
  )
  let overrideBuild = null
  let initialBuild = ""
  let closing = false
  await context.route("**/api/v1/**", async (route) => {
    if (closing) return route.abort().catch(() => {})
    try {
      const response = await route.fetch()
      if (closing) return route.abort().catch(() => {})
      const headers = { ...response.headers() }
      if (!overrideBuild) {
        if (headers["x-paperboat-build"]) initialBuild = headers["x-paperboat-build"]
        await route.fulfill({ response })
        return
      }
      headers["x-paperboat-build"] = overrideBuild
      await route.fulfill({ response, headers })
    } catch {
      await route.abort().catch(() => {})
    }
  })
  const page = await context.newPage()
  const errors = []
  page.on("pageerror", (error) => errors.push(String(error).slice(0, 120)))
  let docNavs = []
  page.on("request", (request) => {
    if (request.isNavigationRequest()) docNavs.push(new URL(request.url()).pathname)
  })
  try {
    await page.goto(`${origin}/terminals`)
    await page.getByRole("tab", { name: /^Closed/ }).waitFor()
    const sawInitial = page.waitForResponse((r) => r.url().includes("/api/v1/"))
    await page.getByRole("tab", { name: /^Closed/ }).click()
    await sawInitial
    pass("update / API responses carry x-paperboat-build", Boolean(initialBuild), initialBuild || "missing")

    // Receive a newer build on a normal API answer, then click a sidebar link: it must load the full page anew.
    overrideBuild = "new-build-check"
    const sawNew = page.waitForResponse(
      (r) => r.url().includes("/api/v1/") && r.headers()["x-paperboat-build"] === "new-build-check",
    )
    await page.getByPlaceholder("Search terminals").fill("a")
    await sawNew
    await page.waitForTimeout(100)
    docNavs = []
    await Promise.all([page.waitForURL(/\/files/), page.getByRole("link", { name: "Files", exact: true }).click()])
    await page.waitForTimeout(300)
    pass(
      "update / navigation after version change loads anew",
      docNavs.includes("/files"),
      `document navigations: ${docNavs.join(", ") || "none"}`,
    )

    // With the same target build still returned, returning to the tab must not reload in a circle.
    docNavs = []
    await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
    await page.waitForTimeout(500)
    pass(
      "update / same new build does not reload in a circle",
      docNavs.length === 0,
      `document navigations: ${docNavs.join(", ")}`,
    )

    // An open terminal must never reload on a version change when returning to the tab.
    overrideBuild = "newer-build-terminal"
    const sawTerminalNew = page.waitForResponse(
      (r) => r.url().includes("/api/v1/") && r.headers()["x-paperboat-build"] === "newer-build-terminal",
    )
    await page.goto(`${origin}/terminals/new?machine=m1&workspace=personal`)
    await page.locator("[data-terminal-phase]").first().waitFor({ state: "attached" })
    await sawTerminalNew
    await page.waitForTimeout(100)
    docNavs = []
    await page.evaluate(() => {
      document.dispatchEvent(new Event("visibilitychange"))
      window.dispatchEvent(new Event("blur"))
      window.dispatchEvent(new Event("focus"))
    })
    await page.waitForTimeout(500)
    pass(
      "update / open terminal does not reload on version change",
      docNavs.length === 0,
      `document navigations: ${docNavs.join(", ")}`,
    )
    pass("update / no script errors", errors.length === 0, errors[0])
  } catch (error) {
    pass("update / check ran to end", false, String(error.message ?? error).split("\n")[0])
  } finally {
    closing = true
    await context.close()
  }
}
await checkReloadOnUpdate()
await browser.close()
process.exit(failed ? 1 : 0)
