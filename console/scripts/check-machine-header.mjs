// A machine page's tabs stay where they are while its answers come in, for who may edit its tags and who may not, with
// and without tags: the machine is held first, then the workspace's tags. Against pages-stub.mjs.
//   Run: ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-machine-header.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
let failed = 0

// Who looks, and the stub's cookies for it. Each first visits this machine.
const roles = {
  "own machine": { "pb-workspace": "personal", "pb-dev-session": "rows" },
  "team owner": { "pb-workspace": "acme", "pb-dev-session": "rows" },
  maintainer: { "pb-workspace": "acme", "pb-dev-session": "member", "pb-stub": "maintainer" },
}
for (const [role, cookies] of Object.entries(roles)) {
  for (const tags of [[], ["tag:prod"]]) {
    const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
    await context.addCookies(Object.entries(cookies).map(([name, value]) => ({ name, value, url: origin })))
    const held = { machine: Promise.withResolvers(), tags: Promise.withResolvers() }
    await context.route(/\/api\/v1\/machines\/m1$/, async (route) => {
      await held.machine.promise
      const response = await route.fetch()
      const body = await response.json()
      body.data.tags = tags
      await route.fulfill({ response, json: body })
    })
    await context.route(/\/api\/v1\/workspaces\/[^/]+\/tags$/, async (route) => {
      await held.tags.promise
      await route.continue()
    })
    const page = await context.newPage()
    // From another page by a click, so that the browser asks for the machine itself and its answer can be held.
    await page.goto(`${origin}/access/tokens/new`, { waitUntil: "networkidle", timeout: 120_000 })
    await page.evaluate(() => window.next.router.push("/machines/m1"))
    const top = async () => {
      await page.waitForTimeout(500)
      const tab = page.getByRole("tab", { name: "Overview" }).filter({ visible: true })
      return Math.round((await tab.boundingBox()).y)
    }
    await page.getByRole("tab", { name: "Overview" }).filter({ visible: true }).waitFor({ timeout: 120_000 })
    const tops = [await top()]
    held.machine.resolve()
    await page.getByRole("heading", { name: "homelab" }).filter({ visible: true }).waitFor()
    tops.push(await top())
    held.tags.resolve()
    await page.waitForLoadState("networkidle")
    tops.push(await top())
    const ok = new Set(tops).size === 1
    if (!ok) failed++
    console.log(`${ok ? "PASS" : "FAIL"}  ${role}, ${tags.length ? "tagged" : "untagged"}: the tabs stay  (y ${tops.join(", ")})`)
    await context.close()
  }
}
await browser.close()
process.exit(failed ? 1 : 0)
