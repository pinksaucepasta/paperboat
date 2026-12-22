// G-29: the Machines page's Services tab and the Network tabs (Domains, Regions) of a brand-new account. args {breakDomains}.
import { check, drive, fail, see, textOf, where } from "./lib.mjs"
import { PROBLEM, main, open, settled, sound } from "./pages.mjs"

const EMPTY = "Add your own domain once, then use any name under it for your tunnels and previews."

await drive(async (h) => {
  const page = await h.page({ viewport: { width: 1280, height: 1600 } })
  // sabotage: the domains API is down
  if (h.args.breakDomains) await h.main.route(/\/api\/v1\/[^?]*domains/, (route) => route.fulfill({ status: 503, contentType: "application/json", body: '{"error":{"code":"unavailable","message":"unavailable"}}' }))

  const tabs = [
    { path: "/?tab=services", headings: [], empty: "A service is a port or a device on a machine’s network that you open by name.", action: "New service", block: "#services" },
    { path: "/network/regions", headings: ["Your regions"], empty: "Run your own servers in a region you name", action: "New region" },
    { path: "/network/domains", headings: ["Default domains", "Your domains"], empty: EMPTY, action: "Add domain", block: "#domains" },
    { path: "/network/domains#domains", headings: ["Default domains", "Your domains"], empty: EMPTY, action: "Add domain", block: "#domains" },
  ]
  for (const { path, headings, empty, action, block: id } of tabs) {
    h.step(`${path}: renders with every section filled`)
    const response = await page.goto("about:blank").then(() => page.goto(h.origin + path, { waitUntil: "domcontentloaded" }))
    check(response && response.status() < 400, `${path} answered HTTP ${response?.status()}`)
    await settled(page, path, 60000)
    if (path.startsWith("/network")) for (const name of ["Domains", "Regions"]) await see(page, main(page).getByRole("link", { name, exact: true }), `${path}: the ${name} tab`)
    for (const heading of headings) await see(page, main(page).getByRole("heading", { name: heading }), `${path}: the ${heading} section`)

    h.step(`${path}: the empty state and its action`)
    const block = id ? main(page).locator(id) : main(page)
    await see(page, block.getByText(empty), `${path}: the empty state`, 45000)
    await see(page, block.getByRole("button", { name: action }), `${path}: the ${action} action`)
    if (path.includes("#")) await see(page, block.getByRole("heading", { name: "Domains" }), "the Domains heading")
    const text = await settled(page, path)
    sound(text, path)
    const blank = await main(page).locator("section:visible").evaluateAll((sections) => sections.filter((section) => section.innerText.trim().split("\n").filter(Boolean).length < 2).map((section) => section.id || section.innerText.trim() || "(empty)"))
    check(blank.length === 0, `${path}: blank panel(s): ${blank.join(", ")}`)
    if (path.includes("#")) {
      const visible = await block.evaluate((element) => element.getBoundingClientRect().top < window.innerHeight && element.getBoundingClientRect().bottom > 0)
      check(visible, `${path}: the Domains block is not in view`)
    }
  }

  // The first list comes with the page from the console's server; the browser reads it again within 60 s.
  h.step("the browser reads the domains again")
  const again = await page.waitForResponse((response) => /\/api\/v1\/domains\b/.test(response.url()), { timeout: 90000 })
  check(again.status() === 200, `the domains API answered HTTP ${again.status()}`)

  h.step("Add domain opens its form")
  await main(page).locator("#domains").getByRole("button", { name: "Add domain" }).first().click()
  const dialog = page.getByRole("dialog")
  await see(page, dialog, "the Add domain dialog")
  const words = await dialog.innerText()
  if (PROBLEM.test(words)) fail(`the Add domain dialog shows an error at ${where(page)}: ${await textOf(page)}`)
  const fields = await dialog.locator('input:visible, textarea:visible').count()
  const upgrade = /upgrade|pro\b/i.test(words)
  check(fields > 0 || upgrade, `the Add domain dialog is a dead end: ${words.replace(/\s+/g, " ").slice(0, 200)}`)
  await h.shot(page, "add-domain")

  h.noServerErrors("/network of a new account")
  return { dialog_fields: fields, dialog_mentions_upgrade: upgrade }
})
