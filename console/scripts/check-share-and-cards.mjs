// Browser check of "Share" on a machine and of the Machines page's cards, against the stub (scripts/pages-stub.mjs, fresh: it keeps
// shares in memory). Nothing real is read or changed.
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-share-and-cards.mjs
import { stubMachines } from "./machine-stub.mjs"
import { files } from "./pages-stub.mjs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
let failed = 0
const pass = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const open = async (scenario, path, { width = 1440, height = 900, touch = false, workspace = "personal" } = {}) => {
  const context = await browser.newContext({ viewport: { width, height }, hasTouch: touch, isMobile: touch })
  await context.addCookies([
    { name: "pb-dev-session", value: scenario, url: origin },
    { name: "pb-workspace", value: workspace, url: origin },
  ])
  await stubMachines(context, { inbox: { m1: files } })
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
    pass(
      "with several teams none is chosen, and Share waits",
      /Choose a team/.test(await field.innerText()) && (await share.isDisabled()),
    )
    await field.click()
    const refused = await page.locator('[role="option"][aria-disabled="true"]').allInnerTexts()
    pass(
      "teams that can't take it say why",
      refused.some((t) => /Bank/.test(t) && /sign in/.test(t)) &&
        refused.some((t) => /Old project/.test(t) && /suspended/.test(t)),
      refused.join(", "),
    )
    await page.getByRole("option", { name: /^Full/ }).click()
    await share.click()
    await dialog.getByRole("alert").waitFor()
    pass(
      "a team at its limit is said in the dialog, the choice kept",
      /limit reached: 100 of 100 machines/.test(await text(dialog)) && /Full/.test(await field.innerText()),
    )
    await field.click()
    await page.getByRole("option", { name: /^Platform/ }).click()
    pass(
      "another choice clears the error and says who accepts",
      (await dialog.getByRole("alert").count()) === 0 && /owner or admin accepts it/.test(await text(dialog)),
    )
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
    await dialog
      .getByRole("button", { name: "Cancel" })
      .or(dialog.getByText(/already here/))
      .first()
      .waitFor()
    pass(
      "the team's side is the same dialog",
      /^Share a machine with Acme/.test(await text(dialog)),
      await text(dialog),
    )
    await page.context().close()
  }),
  flow("a file's link", async () => {
    const page = await open("rows", "/files?machine=m1")
    await page.getByRole("button", { name: "Share files", exact: true }).filter({ visible: true }).first().click()
    const dialog = page.getByRole("dialog")
    const who = dialog.getByRole("button", { name: /^Who can open it/ })
    await who.waitFor()
    const boxes = await dialog
      .locator("[data-slot=field] button")
      .evaluateAll((all) => all.map((one) => Math.round(one.getBoundingClientRect().height)))
    pass(
      "Machine, Who can open it and Ends are three boxes of one height",
      boxes.length === 3 && new Set(boxes).size === 1,
      boxes.join(" | "),
    )
    await who.click()
    await page.getByRole("menuitemradio").first().waitFor()
    const offered = await page.getByRole("menuitemradio").allInnerTexts()
    pass(
      "on Free: one Only me, no link for anyone, and what Pro adds",
      offered.filter((one) => /^Only me/.test(one)).length === 1 &&
        !offered.some((one) => /^Anyone/.test(one)) &&
        (await page.getByRole("menuitem", { name: /Anyone with the link.*Upgrade/s }).count()) === 1,
      offered.join(" | "),
    )
    await page.getByRole("menuitemradio", { name: /^People I choose/ }).click()
    await dialog.getByRole("button", { name: "Who can open it: People I choose" }).waitFor()
    await dialog.getByRole("button", { name: /^Ends/ }).click()
    await page.getByRole("menuitemradio", { name: "In 1 hour" }).click()
    await dialog.getByRole("button", { name: "Ends: In 1 hour" }).waitFor()
    pass("both choices are kept", true)
    await page.context().close()
  }),
  flow("cards", async () => {
    const page = await open("rows", "/")
    const card = page.locator("main section").first()
    await card.getByRole("slider").waitFor()
    const rows = page.locator("#machines-table tbody tr")
    await card.getByRole("button", { name: "Online" }).click()
    await rows.nth(4).waitFor({ state: "detached" })
    pass("online filters the table", /status:online/.test(await page.getByPlaceholder("Search machines").inputValue()))
    await card.getByRole("button", { name: "Offline" }).click()
    pass(
      "offline filters the table",
      /status:offline/.test(await page.getByPlaceholder("Search machines").inputValue()),
    )
    await card.getByRole("button", { name: "Offline" }).click()
    await card.getByRole("button", { name: "Linux: 2" }).click()
    await rows.nth(2).waitFor({ state: "detached" })
    pass("a system's count filters the table to as many rows", (await rows.count()) === 2)
    await card.getByRole("button", { name: "App: 1" }).click()
    await rows.nth(1).waitFor({ state: "detached" })
    pass("the App count filters the table too", /Pixel 9/.test(await text(rows.first())), await text(rows.first()))
    await card.getByRole("button", { name: "App: 1" }).click()
    await rows.nth(4).waitFor()
    pass("again clears it", (await page.getByPlaceholder("Search machines").inputValue()) === "")
    await page.getByRole("button", { name: "Filter" }).first().click()
    await page.getByRole("menuitem", { name: "OS" }).click()
    await page.getByRole("menuitemradio", { name: "Windows" }).click()
    await page.locator("[data-filter=os]").waitFor()
    await rows.nth(1).waitFor({ state: "detached" })
    pass("the table's own filter has the systems", /old-thinkpad/.test(await text(rows.first())))
    const heights = await card.locator("> div").evaluateAll((all) => all.map((one) => one.offsetHeight))
    pass(
      "the three cards are equally high, and low",
      new Set(heights).size === 1 && heights[0] <= 160,
      heights.join(", "),
    )
    await card.getByRole("slider").focus()
    await page.keyboard.press("End")
    const readout = page.locator("[data-bar-readout]") // in a portal, outside the card
    pass(
      "the arrow keys read out a bar's exact values",
      /Direct .*Relay .*Edge/.test(await text(readout)),
      await text(readout),
    )
    await card.getByRole("button", { name: /billing period/ }).click()
    await page.getByRole("menuitemradio", { name: "Last 24 hours" }).click()
    const link = card.getByRole("link", { name: "Bandwidth" })
    pass("Bandwidth leads to the same period on Usage", (await link.getAttribute("href")) === "/usage?period=24h")
    await link.click()
    await page.locator('[data-filter=period][data-filter-value="24h"]').waitFor()
    pass(
      "Usage has upload and download, the source menu and the split",
      (await page.locator("[data-filter=hosting]").count()) === 1 && (await page.locator("main dl dt").count()) === 3,
    )
    await page.locator("[data-filter=hosting] button").first().click()
    await page.getByRole("menuitemradio", { name: "Self-hosted" }).click()
    await page.locator('[data-filter=hosting][data-filter-value="self_hosted"]').waitFor()
    pass("a source leaves direct traffic out", !(await page.locator("main dl").innerText()).includes("Direct"))
    await page.context().close()
  }),
  flow("readout under the header", async () => {
    for (const width of [1440, 390]) {
      const page = await open("many", "/usage", { width, height: 500 }) // short, so the chart can reach the header
      const chart = page.locator("main").getByRole("slider").first()
      await chart.waitFor()
      const header = await page
        .locator("header")
        .first()
        .evaluate((el) => el.getBoundingClientRect().bottom)
      // The chart's top against the header's bottom: no room above it.
      await chart.evaluate((el, top) => {
        el.style.scrollMarginTop = `${top}px`
        el.scrollIntoView({ block: "start" })
        el.focus({ preventScroll: true })
      }, header)
      const at = await chart.boundingBox()
      for (const key of ["Home", "End"]) {
        await page.keyboard.press(key)
        await page.waitForTimeout(100)
        const box = await page.locator("[data-bar-readout]").boundingBox()
        pass(
          `the ${key === "Home" ? "first" : "last"} bar's readout is whole and below the header at ${width}`,
          Math.abs(at.y - header) <= 2 && box.y >= header && box.x >= 0 && box.x + box.width <= width,
          `chart top ${at.y}, header ${header}, readout ${box.x},${box.y} ${box.width}x${box.height}`,
        )
      }
      await page.context().close()
    }
  }),
  flow("touch", async () => {
    const page = await open("many", "/", { width: 390, touch: true })
    const chart = page.locator("main section").first().getByRole("slider")
    await chart.waitFor()
    await chart.tap()
    const readout = page.locator("[data-bar-readout]")
    pass("a tap reads out a bar, unexplained traffic included", /Other/.test(await text(readout)), await text(readout))
    const box = await readout.boundingBox()
    pass("the readout stays on a phone's screen", box.x >= 0 && box.x + box.width <= 390, `${box.x}+${box.width}`)
    await page.context().close()
  }),
])
await browser.close()
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
