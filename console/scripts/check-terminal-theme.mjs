// The terminal theme, against scripts/pages-stub.mjs (its header says how to start the stub and the console): a pick in a
// terminal stays in this browser, "Use everywhere" makes it the account's default, "Use account default" clears the pick,
// Account sets the default, and an open terminal follows a default changed elsewhere.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-terminal-theme.mjs
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.env.OUT
if (out) mkdirSync(out, { recursive: true })
const colors = { automatic: "rgb(18, 18, 18)", Dracula: "rgb(40, 42, 54)", Nord: "rgb(46, 52, 64)" }
let failed = 0

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
async function run(name, options) {
  const context = await browser.newContext({ colorScheme: "dark", ...options })
  context.setDefaultTimeout(8000)
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([key, value]) => ({
      name: key,
      value,
      url: origin,
    })),
  )
  // The server's word that something of the account changed: held until `tell`.
  let generation = 1
  let tell = () => {}
  await context.route("**/api/v1/machines/events*", async (route) => {
    if (new URL(route.request().url()).searchParams.get("generation") === String(generation))
      await new Promise((resolve) => (tell = resolve))
    await route.fulfill({ json: { data: { generation: String(generation) } } }).catch(() => {})
  })
  const page = await context.newPage()
  const shot = (what) => out && page.screenshot({ path: `${out}/${name}-${what}.png` })
  const set = (terminal_theme) =>
    page.evaluate(
      (body) =>
        fetch("/api/v1/me/preferences", {
          method: "PATCH",
          headers: { "content-type": "application/json" },
          body,
        }).then((r) => r.ok),
      JSON.stringify({ terminal_theme }),
    )
  const saved = () =>
    page.evaluate(() =>
      fetch("/api/v1/me/preferences")
        .then((r) => r.json())
        .then((r) => r.data.terminal_theme),
    )
  /** Waits until the terminal is drawn on this colour. */
  const drawn = async (color) =>
    void (await page.waitForFunction((color) => {
      let at = document.querySelector(".terminal-host")
      while (at && /^(rgba\(0, 0, 0, 0\)|transparent)$/.test(getComputedStyle(at).backgroundColor))
        at = at.parentElement
      return at && getComputedStyle(at).backgroundColor === color
    }, color))
  const terminal = async () => {
    await page.goto(`${origin}/terminals/term_1`)
    await page.locator(".terminal-host textarea").first().waitFor({ state: "attached" })
  }
  const item = (text, role = "menuitem") => page.getByRole(role, { name: text, exact: true })
  // On a phone the themes are inside More.
  const menu = async () => {
    if (!options.isMobile) return page.getByRole("button", { name: "Theme", exact: true }).click()
    await page.getByRole("button", { name: "More", exact: true }).click()
    await item("Theme").click()
  }
  const step = async (what, test) => {
    try {
      const result = await test()
      const ok = result === undefined || result === true
      if (!ok) failed++
      console.log(`${ok ? "PASS" : "FAIL"}  ${name} / ${what}${ok ? "" : `  (${result})`}`)
    } catch (error) {
      failed++
      console.log(`FAIL  ${name} / ${what}  (${error.message.split("\n")[0]})`)
      await shot(`failed-${failed}`)
    }
  }

  await terminal()
  await set("automatic")
  await step("a terminal opens in Automatic", () => drawn(colors.automatic))
  await step("a pick is this browser's only", async () => {
    await menu()
    if (!(await item("Use everywhere").isDisabled())) return "Use everywhere is offered without a pick"
    await item("Dracula", "menuitemradio").click()
    await drawn(colors.Dracula)
    await shot("menu")
    return (await saved()) === "automatic" || "the account's default changed"
  })
  await step("Account says what this browser uses", async () => {
    await page.goto(`${origin}/account#terminal`)
    await page.getByText("This browser uses Dracula.").waitFor()
    await page.locator("#terminal-theme:enabled").waitFor()
    await shot("account-own-pick")
    await page.getByRole("button", { name: "Use account default" }).click()
    await page.getByText("This browser uses Dracula.").waitFor({ state: "detached" })
  })
  await step("Account sets the default, and a terminal opens in it", async () => {
    await page.locator("#terminal-theme").click()
    await item("Nord", "menuitemradio").click()
    await page.locator("#terminal-theme", { hasText: "Nord" }).waitFor()
    await page.keyboard.press("Escape")
    await page.locator("#terminal-theme:enabled").waitFor()
    await shot("account")
    await terminal()
    await drawn(colors.Nord)
  })
  await step("Use account default clears a pick, Use everywhere saves it", async () => {
    await menu()
    await item("Dracula", "menuitemradio").click()
    await drawn(colors.Dracula)
    await item("Use account default").click()
    await drawn(colors.Nord)
    if (
      !(await item("Use everywhere")
        .isVisible()
        .catch(() => false))
    )
      await menu()
    await item("Dracula", "menuitemradio").click()
    await item("Use everywhere").click()
    for (let tries = 0; tries < 20 && (await saved()) !== "dracula"; tries++) await page.waitForTimeout(100)
    await page.waitForFunction(() => localStorage.getItem("paperboat:terminal-theme") === null)
    return (await saved()) === "dracula" || (await saved())
  })
  await step("an open terminal follows a default changed elsewhere", async () => {
    await drawn(colors.Dracula)
    await page.waitForRequest("**/api/v1/machines/events*", { timeout: 15_000 }).catch(() => {})
    await set("nord")
    generation++
    tell()
    await drawn(colors.Nord)
  })
  await set("automatic")
  await context.close()
}
await run("desktop", { viewport: { width: 1280, height: 800 } })
await run("phone", { viewport: { width: 390, height: 800 }, hasTouch: true, isMobile: true })
await browser.close()
process.exit(failed ? 1 : 0)
