// Help (Docs, Support, Status) in the account menu and ⌘K, and API tokens as a tab of Access, against scripts/pages-stub.mjs (its header says how to start the stub and the console).
// The console is built with PAPERBOAT_DOCS_URL set.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-help-and-access.mjs
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.env.OUT
if (out) mkdirSync(out, { recursive: true })
let failed = 0
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })

async function run(name, options, workspace = "personal") {
  const context = await browser.newContext(options)
  context.setDefaultTimeout(8000)
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": workspace }).map(([key, value]) => ({
      name: key,
      value,
      url: origin,
    })),
  )
  const page = await context.newPage()
  const shot = (what) => out && page.screenshot({ path: `${out}/${name}-${what}.png` })
  const step = async (what, test) => {
    let ok = false
    let detail = ""
    try {
      const result = await test()
      ok = result === undefined || result === true
      if (typeof result === "string") detail = result
    } catch (error) {
      detail = error.message.split("\n")[0]
      await shot(`failed-${++failed}`)
    }
    if (!ok) failed++
    console.log(`${ok ? "PASS" : "FAIL"}  ${name} / ${what}${ok || !detail ? "" : `  (${detail})`}`)
    await page.keyboard.press("Escape")
  }
  const phone = options.isMobile

  await page.goto(origin)
  await page.getByText("homelab").filter({ visible: true }).first().waitFor()
  await shot("home")
  const openHelp = async () => {
    if (phone)
      await page
        .getByRole("button", { name: /sidebar/i })
        .first()
        .click()
    await page.locator('[data-slot="sidebar-footer"] button').filter({ visible: true }).click()
    await page.getByRole("menuitem").first().waitFor()
  }
  await step("Help has Docs, Support and Status with their addresses", async () => {
    await openHelp()
    await page.waitForTimeout(300)
    await shot("help")
    const links = await page
      .getByRole("menuitem")
      .evaluateAll((list) => list.map((item) => `${item.textContent.trim()} ${item.href}`))
    const at = links.findIndex((link) => link.startsWith("Docs http"))
    return (
      (at > 0 &&
        links[at + 1].startsWith("Support mailto:help@") &&
        links[at + 2].startsWith("Status https://status.")) ||
      JSON.stringify(links)
    )
  })
  if (phone) {
    await page.reload()
    await page.getByText("homelab").filter({ visible: true }).first().waitFor()
    await page.waitForLoadState("networkidle").catch(() => {})
  }
  // The header hydrates after the sidebar, and ⌘K does nothing until it has: the key's name (Ctrl K) is rendered only then.
  const searchReady = () =>
    page.waitForFunction(
      () =>
        /Mac|iPhone|iPad/.test(navigator.platform) ||
        [...document.querySelectorAll('button[aria-label="Search"] kbd')].some((key) => key.textContent === "Ctrl K"),
    )
  for (const word of ["docs", "support", "api tokens"])
    await step(`⌘K finds "${word}"`, async () => {
      await searchReady()
      await page.keyboard.press("Control+k")
      await page.getByPlaceholder("Search or run a command").fill(word)
      await page
        .getByRole("option", { name: new RegExp(word, "i") })
        .first()
        .waitFor()
      if (word === "docs") await shot("palette")
    })
  await step(
    "the sidebar has no entry of its own for API tokens",
    async () => (await page.locator('[data-slot="sidebar"] a', { hasText: "API tokens" }).count()) === 0,
  )
  await step("API tokens is a tab of Access with its own address", async () => {
    await page.goto(`${origin}/access`)
    await page.getByRole("tab", { name: "API tokens" }).click()
    await page.waitForURL(/\/access\?tab=tokens$/)
    await page.getByRole("button", { name: "Create token" }).first().waitFor()
    await page.waitForTimeout(300)
    await shot("tokens")
  })
  await step("Create token is under Access and API tokens", async () => {
    await page.getByRole("button", { name: "Create token" }).first().click()
    await page.waitForURL(/\/access\/tokens\/new$/)
    await page.locator("#token-name").waitFor()
    await shot("token-new")
    return (await page.locator('header a[href="/access?tab=tokens"]').count()) === 1
  })
  await step("someone who may not see the policy has what they can reach and the API tokens", async () => {
    await context.addCookies([{ name: "pb-dev-session", value: "member", url: origin }])
    await page.route(/\/api\/v1\/workspaces\/[^/]+\/policy\/explain$/, (route) =>
      route.fulfill({
        json: {
          data: {
            what_can: ["terminal", "managed_ssh"].map((action) => ({
              subject: "user:ana@example.test",
              target: "machine:homelab",
              action,
              reason: "rule",
            })),
          },
        },
      }),
    )
    await page.goto(`${origin}/access`)
    await page.locator("[data-my-access]").getByText("homelab").waitFor()
    await shot("member")
    const tabs = await page.getByRole("tab").allInnerTexts()
    await page.getByRole("tab", { name: "API tokens" }).click()
    await page.getByRole("button", { name: "Create token" }).first().waitFor()
    return JSON.stringify(tabs) === '["What you can reach","API tokens"]' || JSON.stringify(tabs)
  })
  await context.close()
}
const phone = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, hasTouch: true, isMobile: true }
await Promise.all([
  run("desktop", { viewport: { width: 1440, height: 900 } }),
  run("desktop-dark", { viewport: { width: 1440, height: 900 }, colorScheme: "dark" }, "acme"),
  run("phone", phone),
  run("phone-dark", { ...phone, colorScheme: "dark" }, "acme"),
])
await browser.close()
process.exit(failed ? 1 : 0)
