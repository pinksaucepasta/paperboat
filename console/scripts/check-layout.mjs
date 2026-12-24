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

// Network has tabs, like a machine page: Domains, Regions (each a route); /network shows the first.
const tabLinks = await page
  .locator("main nav a")
  .evaluateAll((els) => els.map((a) => [a.textContent?.trim(), new URL(a.href).pathname]))
log(
  JSON.stringify(tabLinks) ===
    JSON.stringify([
      ["Domains", "/network/domains"],
      ["Regions", "/network/regions"],
    ]),
  "Network has the tabs Domains and Regions",
  JSON.stringify(tabLinks),
)

// The default domains name each kind: Private (the machine domain) or Public (tunnels). Your own domains follow them.
await open("/network/domains")
const addresses = page.locator("section").filter({ has: page.getByRole("heading", { name: "Default domains" }) })
await addresses.waitFor({ timeout: 30000 }).catch(() => {})
const kinds = await addresses
  .locator("div.min-h-14")
  .evaluateAll((els) => els.map((el) => el.innerText.replace(/\s+/g, " ")))
log(
  kinds.length > 0 && kinds.every((k) => /(Private|Public): /.test(k)),
  "every default domain is marked Private or Public",
  kinds.join(" | "),
)
log(
  kinds.some((k) => /Private: /.test(k)) && kinds.some((k) => /Public: /.test(k)),
  "the default domains group Private and Public",
)
log(
  kinds.some((k) => /Machines Private: /.test(k)),
  "the machine domain is marked Private",
)

const domains = page.locator("section#domains")
await domains.waitFor({ timeout: 30000 }).catch(() => {})
log((await domains.count()) === 1, "Network has a Domains section")
const marks = await domains
  .locator('[data-slot="badge"]')
  .allInnerTexts()
  .catch(() => [])
log(
  marks.length > 0 && marks.every((m) => m === "Private" || m === "Public"),
  "every domain row is marked Private or Public",
  marks.join(","),
)
const heading = domains
  .locator("h2, h3")
  .filter({ hasText: /Your domains/ })
  .first()
log((await heading.count()) === 1, "the section is headed Your domains")

await open("/domains")
log(path() === "/network/domains#domains", "/domains redirects to Network, Domains section", path())
await page.waitForTimeout(1500)
log((await page.locator("section#domains").count()) === 1, "the redirect lands on the Domains section")

await open("/terminals")
const recordings = page
  .getByRole("radio", { name: "Recordings" })
  .or(page.getByRole("tab", { name: "Recordings" }))
  .or(page.getByRole("button", { name: /^Recordings/ }))
log((await recordings.count()) >= 1, "Terminals has a Recordings view next to Open and Closed")
await recordings.first().click()
await page.waitForTimeout(1500)
const pressed = () => recordings.first().getAttribute("aria-selected")
log(
  (await pressed()) === "true" && path().startsWith("/terminals"),
  "choosing it shows recordings inside Terminals",
  path(),
)

await open("/recordings")
log(path() === "/terminals?view=recordings", "/recordings redirects to Terminals?view=recordings", path())
await page.waitForTimeout(1500)
log((await pressed()) === "true", "the redirect opens the recordings view")

await open("/environment/settings")
const vault = page
  .getByText(/^(Your variables are encrypted|Unlock your variables|Choose an environment password)/)
  .first()
await vault.waitFor({ timeout: 30000 }).catch(() => {})
log((await vault.count()) === 1, "Environment settings show the password section")
const env = await page.locator('[data-slot="sidebar-inset"]').innerText()
log(/Unlock|Choose an environment password/.test(env), "the password section says its state")
log(
  /recovery code|Forgot password/i.test(env) || /Choose an environment password/.test(env),
  "the recovery path is in sight (or no password is set yet)",
)

// Closing a dialog puts the focus back on its button, also when a field in the dialog took it on opening.
await open("/network/domains")
const add = page.getByRole("button", { name: "Add domain" }).filter({ visible: true }).first()
await add.waitFor({ timeout: 30000 }).catch(() => {})
await page.waitForTimeout(1500)
await add.focus()
await page.keyboard.press("Enter")
const dialog = page.getByRole("dialog")
await dialog.waitFor({ timeout: 10000 }).catch(() => {})
log(
  await dialog
    .locator("input")
    .first()
    .evaluate((input) => input === document.activeElement),
  "a dialog opens with its field focused",
)
await page.keyboard.press("Escape")
await dialog.waitFor({ state: "detached", timeout: 10000 }).catch(() => {})
await page.waitForTimeout(200)
log(await add.evaluate((button) => button === document.activeElement), "closing it puts the focus back on its button")

// The open tab is in sight when its row is wider than the page.
await page.setViewportSize({ width: 390, height: 844 })
await open("/machines/m1/usage")
const current = page.locator('nav[aria-label="Machine"] a[aria-current="page"]')
await current.waitFor({ timeout: 30000 }).catch(() => {})
await page.waitForTimeout(1500)
const seen = await current.evaluate((tab) => {
  const [a, b] = [tab.getBoundingClientRect(), tab.parentElement.getBoundingClientRect()]
  return a.left >= b.left && a.right <= b.right
})
log(seen, "a machine page's open tab is in sight on a phone")
await page.setViewportSize({ width: 1280, height: 900 })

// A list that could not load keeps its message while it is tried again: no placeholders, no headers above nothing.
let hold = 0
await page.route(/\/api\/v1\/.*recordings/, async (route) => {
  await new Promise((resolve) => setTimeout(resolve, hold))
  await route.fulfill({ status: 503, json: { error: { code: "internal_error", message: "Try again in a moment." } } })
})
await open("/terminals")
await recordings.first().click()
const failure = page.getByText("Couldn’t load recordings.")
await failure.waitFor({ timeout: 30000 }).catch(() => {})
log((await failure.count()) === 1, "a list that fails to load says so")
log((await page.locator("main table").count()) === 0, "and shows no table headers above it")
hold = 1000
await page.getByRole("button", { name: "Retry" }).click()
await page.waitForTimeout(500)
log(
  (await failure.isVisible()) && (await page.getByRole("button", { name: "Retrying…" }).isDisabled()),
  "the message stays while it is tried again",
)

await browser.close()
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
