// Console layout (W-14): Domains is a section of Network (its Addresses tab) with each domain marked Private or Public, Recordings is a view of
// Terminals, Environment settings always show the password with the recovery path, the sidebar has no Domains or
// Recordings entry, and the old /domains and /recordings URLs redirect.
//   STATE=<playwright storage state> CHROME=<Chromium> CONSOLE_ORIGIN=<console origin> [PW_MODULE=<playwright-core index.mjs>]
//   node check-layout.mjs
// Read-only: nothing is created or changed. The variables stay locked, so the settings show their closed state.
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { STATE, CHROME, CONSOLE_ORIGIN: origin } = process.env
for (const [name, value] of Object.entries({ STATE, CHROME, CONSOLE_ORIGIN: origin }))
  if (!value) throw new Error(`${name} is not set; see the header of check-layout.mjs`)
const browser = await chromium.launch({ executablePath: CHROME })
const ctx = await browser.newContext({ storageState: STATE, viewport: { width: 1280, height: 900 } })
let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const page = await ctx.newPage()
const open = (path) => page.goto(origin + path, { waitUntil: "networkidle", timeout: 120000 })
const path = () => new URL(page.url()).pathname + new URL(page.url()).search + new URL(page.url()).hash

await open("/network")
const nav = page.locator('[data-slot="sidebar"] a, nav a')
const hrefs = await nav.evaluateAll((els) => els.map((a) => new URL(a.href).pathname))
log(hrefs.includes("/network"), "the sidebar has Network")
log(!hrefs.includes("/domains") && !hrefs.includes("/recordings"), "the sidebar has no Domains or Recordings entry")

// Network has tabs, like a machine page: Regions, Addresses, Port names (each a route).
const tabLinks = await page.locator("main nav a").evaluateAll((els) => els.map((a) => [a.textContent?.trim(), new URL(a.href).pathname]))
log(JSON.stringify(tabLinks) === JSON.stringify([["Regions", "/network"], ["Addresses", "/network/addresses"], ["Port names", "/network/port-names"]]), "Network has the tabs Regions, Addresses and Port names", JSON.stringify(tabLinks))

// The default addresses name each kind: Private (the machine domain) or Public (previews, tunnels). Your own domains follow them.
await open("/network/addresses")
const addresses = page.locator("section").filter({ has: page.getByRole("heading", { name: "Default addresses" }) })
await addresses.waitFor({ timeout: 30000 }).catch(() => {})
const kinds = await addresses.locator("div.min-h-14").evaluateAll((els) => els.map((el) => el.innerText.replace(/\s+/g, " ")))
log(kinds.length > 0 && kinds.every((k) => /(Private|Public): /.test(k)), "every default address is marked Private or Public", kinds.join(" | "))
log(kinds.some((k) => /Private: /.test(k)) && kinds.some((k) => /Public: /.test(k)), "the default addresses group Private and Public")
log(kinds.some((k) => /Machine names Private: /.test(k)), "the machine domain is marked Private")

const domains = page.locator("section#domains")
await domains.waitFor({ timeout: 30000 }).catch(() => {})
log((await domains.count()) === 1, "Network has a Domains section")
const marks = await domains.locator('[data-slot="badge"]').allInnerTexts().catch(() => [])
log(marks.length > 0 && marks.every((m) => m === "Private" || m === "Public"), "every domain row is marked Private or Public", marks.join(","))
const heading = domains.locator("h2, h3").filter({ hasText: /Your domains/ }).first()
log((await heading.count()) === 1, "the section is headed Your domains")

await open("/domains")
log(path() === "/network/addresses#domains", "/domains redirects to Network, Domains section", path())
await page.waitForTimeout(1500)
log((await page.locator("section#domains").count()) === 1, "the redirect lands on the Domains section")

await open("/terminals")
const recordings = page.getByRole("radio", { name: "Recordings" }).or(page.getByRole("tab", { name: "Recordings" })).or(page.getByRole("button", { name: /^Recordings/ }))
log((await recordings.count()) >= 1, "Terminals has a Recordings view next to Open and Closed")
await recordings.first().click()
await page.waitForTimeout(1500)
const pressed = () => recordings.first().getAttribute("aria-pressed")
log((await pressed()) === "true" && path().startsWith("/terminals"), "choosing it shows recordings inside Terminals", path())

await open("/recordings")
log(path() === "/terminals?view=recordings", "/recordings redirects to Terminals?view=recordings", path())
await page.waitForTimeout(1500)
log((await pressed()) === "true", "the redirect opens the recordings view")

await open("/environment/settings")
const vault = page.getByText(/^(Your variables are encrypted|Unlock your variables|Choose an environment password)/).first()
await vault.waitFor({ timeout: 30000 }).catch(() => {})
log((await vault.count()) === 1, "Environment settings show the password section")
const env = await page.locator('[data-slot="sidebar-inset"]').innerText()
log(/Unlock|Choose an environment password/.test(env), "the password section says its state")
log(/recovery code|Forgot password/i.test(env) || /Choose an environment password/.test(env), "the recovery path is in sight (or no password is set yet)")

await browser.close()
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
