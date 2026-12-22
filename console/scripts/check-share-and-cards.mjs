// Browser check of "Share" on a machine and of the Machines page's cards, against the stub (scripts/pages-stub.mjs, fresh: it keeps
// shares in memory). Nothing real is read or changed.
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-share-and-cards.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
let failed = 0
const pass = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const open = async (scenario, path, { width = 1440, touch = false, workspace = "personal" } = {}) => {
  const context = await browser.newContext({ viewport: { width, height: 900 }, hasTouch: touch, isMobile: touch })
  await context.addCookies([{ name: "pb-dev-session", value: scenario, url: origin }, { name: "pb-workspace", value: workspace, url: origin }])
  const page = await context.newPage()
  page.setDefaultTimeout(30_000)
  await page.goto(origin + path, { timeout: 60_000 })
  return page
}
const text = async (locator) => (await locator.innerText()).replace(/\s+/g, " ")
const shareDialog = async (page) => {
  await page.getByRole("button", { name: "Share", exact: true }).filter({ visible: true }).first().click()
  return page.getByRole("dialog")
}
const flow = async (name, run) => run().catch((error) => pass(name, false, error.message.split("\n")[0]))

await Promise.all([
  flow("one team", async () => {
    const page = await open("rows", "/machines/m4")
    const dialog = await shareDialog(page)
    const field = dialog.getByLabel("Team")
    await field.waitFor()
    pass("one team is already chosen", (await field.inputValue()) === "acme")
    pass("no Create team, Open or Not now", !/create|open|not now/i.test(await text(dialog)), await text(dialog))
    await dialog.getByRole("button", { name: "Share", exact: true }).click()
    await page.getByText("old-thinkpad is shared with Acme").waitFor()
    await dialog.waitFor({ state: "hidden" })
    pass("Share shares, closes and names the team in the toast", true)
    const again = await shareDialog(page)
    await again.getByRole("button", { name: "Stop sharing" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Stop sharing" }).click()
    await page.getByText("old-thinkpad is no longer shared with Acme").waitFor()
    await again.getByLabel("Team").waitFor()
    pass("Stop sharing takes the team off and offers it again", true)
    await page.context().close()
  }),
  flow("several teams", async () => {
    const page = await open("teams", "/machines/m4")
    const dialog = await shareDialog(page)
    const field = dialog.getByLabel("Team")
    await field.waitFor()
    const share = dialog.getByRole("button", { name: "Share", exact: true })
    pass("with several teams none is chosen, and Share waits", (await field.inputValue()) === "" && (await share.isDisabled()))
    const refused = await field.locator("option:disabled").allInnerTexts()
    pass("teams that can't take it say why", refused.some((t) => /Bank \(sign in/.test(t)) && refused.some((t) => /Old project \(suspended/.test(t)), refused.join(", "))
    await field.selectOption("full")
    await share.click()
    await dialog.getByRole("alert").waitFor()
    pass("a team at its limit is said in the dialog, the choice kept", /limit reached: 100 of 100 machines/.test(await text(dialog)) && (await field.inputValue()) === "full")
    await field.selectOption("platform")
    pass("another choice clears the error and says who accepts", (await dialog.getByRole("alert").count()) === 0 && /owner or admin accepts it/.test(await text(dialog)))
    await share.click()
    await page.getByText(/old-thinkpad is waiting for an owner or admin of Platform/).waitFor()
    const again = await shareDialog(page)
    await again.getByRole("button", { name: "Withdraw" }).click()
    await again.getByRole("button", { name: "Withdraw" }).waitFor({ state: "detached" })
    pass("a waiting request can be withdrawn", true)
    await page.context().close()
  }),
  flow("no team", async () => {
    const page = await open("noteam", "/machines/m4", { width: 390 })
    const dialog = await shareDialog(page)
    await dialog.getByRole("button", { name: "Create a team" }).click()
    await page.getByRole("dialog").getByText("Create team").first().waitFor()
    pass("without a team, Create a team leads to it", new URL(page.url()).pathname === "/team")
    await page.context().close()
  }),
  flow("from the team", async () => {
    const page = await open("rows", "/", { workspace: "acme" })
    await page.getByRole("button", { name: "Add machine" }).filter({ visible: true }).first().click()
    await page.getByRole("button", { name: "Share a machine you already have" }).click()
    const dialog = page.getByRole("dialog")
    await dialog.getByRole("button", { name: "Cancel" }).or(dialog.getByText(/already here/)).first().waitFor()
    pass("the team's side is the same dialog", /^Share a machine with Acme/.test(await text(dialog)), await text(dialog))
    await page.context().close()
  }),
  flow("a file's link", async () => {
    const page = await open("rows", "/files?machine=m1")
    await page.getByRole("button", { name: "Share a file" }).filter({ visible: true }).first().click()
    const dialog = page.getByRole("dialog")
    await dialog.getByText("Webhooks and APIs get through without signing in").waitFor()
    pass("on Free a public file link says a browser signs in and APIs pass", !/Anyone with the link/.test(await text(dialog)), await text(dialog))
    await dialog.getByRole("button", { name: /Who can open it/ }).click()
    await page.getByRole("menuitemradio", { name: /Only people you choose/ }).click()
    await dialog.getByText("APIs and webhooks have to as well").waitFor()
    pass("a private one closes everything", true)
    await page.context().close()
  }),
  flow("cards", async () => {
    const page = await open("rows", "/")
    const card = page.locator("main section").first()
    await card.getByRole("slider").waitFor()
    const rows = page.locator("#machines-table tbody tr")
    await card.getByRole("button", { name: /online/ }).click()
    await rows.nth(3).waitFor({ state: "detached" })
    pass("online filters the table", /status:online/.test(await page.getByPlaceholder("Search devices").inputValue()))
    await card.getByRole("button", { name: /offline/ }).click()
    pass("offline filters the table", /status:offline/.test(await page.getByPlaceholder("Search devices").inputValue()))
    await card.getByRole("button", { name: /offline/ }).click()
    await page.getByRole("button", { name: "Filter" }).first().click()
    await page.getByRole("menuitem", { name: "OS" }).click()
    await page.getByRole("menuitemradio", { name: "Windows" }).click()
    await page.locator("[data-filter=os]").waitFor()
    await rows.nth(1).waitFor({ state: "detached" })
    pass("the table's own filter has the systems", /old-thinkpad/.test(await text(rows.first())))
    const heights = await card.locator("> div").evaluateAll((all) => all.map((one) => one.offsetHeight))
    pass("the three cards are equally high", new Set(heights).size === 1, heights.join(", "))
    await card.getByRole("slider").focus()
    await page.keyboard.press("End")
    const readout = card.locator("[data-traffic-readout]")
    pass("the arrow keys read out a bar's exact values", /Direct .*Relay .*Edge/.test(await text(readout)), await text(readout))
    await card.getByRole("button", { name: /billing period/ }).click()
    await page.getByRole("menuitemradio", { name: "Last 24 hours" }).click()
    const link = card.getByRole("link", { name: "Bandwidth" })
    pass("Bandwidth leads to the same period on Usage", (await link.getAttribute("href")) === "/usage?period=24h")
    await link.click()
    await page.locator('[data-filter=period][data-filter-value="24h"]').waitFor()
    pass("Usage has upload and download, the source menu and the split", (await page.locator("[data-filter=hosting]").count()) === 1 && (await page.locator("main dl dt").count()) === 3)
    await page.locator("[data-filter=hosting] button").first().click()
    await page.getByRole("menuitemradio", { name: "Self-hosted" }).click()
    await page.locator('[data-filter=hosting][data-filter-value="self_hosted"]').waitFor()
    pass("a source leaves direct traffic out", !(await page.locator("main dl").innerText()).includes("Direct"))
    await page.context().close()
  }),
  flow("touch", async () => {
    const page = await open("many", "/", { width: 390, touch: true })
    const chart = page.locator("main section").first().getByRole("slider")
    await chart.waitFor()
    await chart.tap()
    const readout = page.locator("[data-traffic-readout]")
    pass("a tap reads out a bar, unexplained traffic included", /Other/.test(await text(readout)), await text(readout))
    const box = await readout.boundingBox()
    pass("the readout stays on a phone's screen", box.x >= 0 && box.x + box.width <= 390, `${box.x}+${box.width}`)
    await page.context().close()
  }),
])
await browser.close()
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
