// Help (Docs, Support, Status) in the sidebar and ⌘K, API tokens as a tab of Access, and the status dot on the middle of
// the lowercase letters beside it, against scripts/pages-stub.mjs (its header says how to start the stub and the console).
// The console is built with NEXT_PUBLIC_PAPERBOAT_DOCS_URL and NEXT_PUBLIC_PAPERBOAT_SUPPORT_EMAIL set.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-help-access-dots.mjs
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
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": workspace }).map(([key, value]) => ({ name: key, value, url: origin })),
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
  await step("status dots sit on the middle of the lowercase letters", async () => {
    // The letters' middle is measured from their ink, the dot's from its box; half a pixel is the grid.
    const off = await page.evaluate(() => {
      const canvas = document.createElement("canvas").getContext("2d")
      return [...document.querySelectorAll("main .bg-success.rounded-full")]
        .filter((dot) => dot.checkVisibility() && dot.getBoundingClientRect().width === 8)
        .map((dot) => {
          let row = dot.parentElement
          while (!row.textContent.trim()) row = row.parentElement
          const text = document.createTreeWalker(row, NodeFilter.SHOW_TEXT).nextNode()
          const style = getComputedStyle(text.parentElement)
          canvas.font = `${style.fontWeight} ${style.fontSize} ${style.fontFamily}`
          const x = canvas.measureText("x")
          // A zero-height inline block sits on the baseline.
          const mark = document.createElement("span")
          mark.style.cssText = "display:inline-block;width:0;height:0"
          text.parentElement.insertBefore(mark, text)
          const baseline = mark.getBoundingClientRect().bottom
          mark.remove()
          const box = dot.getBoundingClientRect()
          return [text.data, +((box.top + box.bottom) / 2 - (baseline - x.actualBoundingBoxAscent / 2)).toFixed(2)]
        })
    })
    console.log(`      ${name}: dot below the letters' middle, px: ${JSON.stringify(off)}`)
    return (off.length > 0 && off.every(([, px]) => Math.abs(px) <= 0.75)) || JSON.stringify(off)
  })
  const openHelp = async () => {
    if (phone) await page.getByRole("button", { name: /sidebar/i }).first().click()
    await page.getByRole("button", { name: "Help", exact: true }).click()
    await page.getByRole("menuitem").first().waitFor()
  }
  await step("Help has Docs and Support with their addresses", async () => {
    await openHelp()
    await page.waitForTimeout(300)
    await shot("help")
    const links = await page.getByRole("menuitem").evaluateAll((list) => list.map((item) => `${item.textContent.trim()} ${item.href}`))
    return (links[0]?.startsWith("Docs http") && links[1]?.startsWith("Support mailto:")) || JSON.stringify(links)
  })
  if (phone) await page.reload()
  for (const word of ["docs", "support", "api tokens"])
    await step(`⌘K finds "${word}"`, async () => {
      await page.keyboard.press("Control+k")
      await page.getByPlaceholder("Search or run a command").fill(word)
      await page.getByRole("option", { name: new RegExp(word, "i") }).first().waitFor()
      if (word === "docs") await shot("palette")
    })
  await step("the sidebar has no entry of its own for API tokens", async () => (await page.locator('[data-slot="sidebar"] a', { hasText: "API tokens" }).count()) === 0)
  await step("API tokens is a tab of Access with its own address", async () => {
    await page.goto(`${origin}/access`)
    await page.getByRole("tab", { name: "API tokens" }).click()
    await page.waitForURL(/\/access\?tab=tokens$/)
    await page.getByRole("link", { name: "Create token" }).first().waitFor()
    await page.waitForTimeout(300)
    await shot("tokens")
  })
  await step("Create token is under Access and API tokens", async () => {
    await page.getByRole("link", { name: "Create token" }).first().click()
    await page.waitForURL(/\/access\/tokens\/new$/)
    await page.locator("#token-name").waitFor()
    await shot("token-new")
    return (await page.locator('header a[href="/access?tab=tokens"]').count()) === 1
  })
  await step("someone who may not see the policy has the API tokens tab alone", async () => {
    await page.route(/\/api\/v1\/workspaces\/[^/]+\/policy$/, (route) =>
      route.fulfill({ status: 403, json: { error: { code: "policy_read_forbidden", message: "Only owners, admins and auditors can see the policy." } } }))
    await page.goto(`${origin}/access`)
    await page.getByRole("link", { name: "Create token" }).first().waitFor()
    await shot("tokens-only")
    const tabs = await page.getByRole("tab").allInnerTexts()
    return JSON.stringify(tabs) === '["API tokens"]' || JSON.stringify(tabs)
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
