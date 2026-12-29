// Browser check: ended tunnels, both lasting and temporary, offer only Details and show no live link, copy button,
// action button or Danger zone; an offline lasting tunnel keeps its link, full menu, Pause and Danger zone; search
// offers nothing to copy for ended ones. Against scripts/pages-stub.mjs:
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-ended-tunnels.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"

const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
let failed = 0
const expect = (ok, what) => {
  if (!ok) throw new Error(what)
}
async function step(name, run) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, reducedMotion: "reduce" })
  await context.addCookies([
    { name: "pb-dev-session", value: "rows", url: origin },
    { name: "pb-workspace", value: "personal", url: origin },
  ])
  const page = await context.newPage()
  page.setDefaultTimeout(60_000)
  try {
    await run(page)
    console.log(`PASS  ${name}`)
  } catch (error) {
    failed++
    console.log(`FAIL  ${name}: ${error.message.split("\n").slice(0, 4).join(" ")} (at ${page.url()})`)
  }
  await context.close()
}

const menuItems = (page) => page.getByRole("menuitem").allInnerTexts()
const cases = [
  { kind: "lasting", id: "tunnel_e_lasting", name: "ended-docs" },
  { kind: "temporary", id: "tunnel_e0", name: "ended-reef-0" },
]

for (const { kind, id, name } of cases) {
  await step(`ended ${kind} tunnel: row has no link or copy, menu and right-click have only Details`, async (page) => {
    await page.goto(`${origin}/tunnels?state=ended`)
    const row = page.locator("main tbody tr").filter({ has: page.getByRole("link", { name, exact: true }) })
    await row.waitFor()
    const links = await row.locator("a").evaluateAll((all) => all.map((el) => el.getAttribute("href")))
    expect(JSON.stringify(links) === JSON.stringify([`/tunnels/${id}`]), `row links: ${JSON.stringify(links)}`)
    // The status dot is a HoverTip button ("Ended"); it is not a row action.
    const buttons = (
      await row.locator("button").evaluateAll((all) => all.map((el) => el.getAttribute("aria-label")))
    ).filter((label) => label !== "Ended")
    expect(
      JSON.stringify(buttons) === JSON.stringify([`Actions for ${name}`]),
      `row buttons: ${JSON.stringify(buttons)}`,
    )
    const address = row.locator("td").nth(1)
    expect(!(await address.innerText()).includes("https://"), `address has scheme: ${await address.innerText()}`)
    expect((await address.locator("a, button").count()) === 0, "address cell has a link or button")

    await row.getByRole("button", { name: `Actions for ${name}` }).click()
    await page.getByRole("menuitem", { name: "Details" }).waitFor()
    const dropdown = await menuItems(page)
    expect(JSON.stringify(dropdown) === JSON.stringify(["Details"]), `row menu: ${JSON.stringify(dropdown)}`)
    await page.keyboard.press("Escape")
    await page.getByRole("menuitem").first().waitFor({ state: "detached" })

    // The row's context-menu trigger covers the plain address text, so
    // Playwright's hit test never reaches the cell; a real right-click
    // still opens the menu (the event bubbles to the trigger).
    await address.click({ button: "right", force: true })
    await page.getByRole("menuitem", { name: "Details" }).waitFor()
    const contextMenu = await menuItems(page)
    expect(
      JSON.stringify(contextMenu) === JSON.stringify(["Details"]),
      `right-click menu: ${JSON.stringify(contextMenu)}`,
    )
    await page.keyboard.press("Escape")
  })

  await step(`ended ${kind} tunnel: page has no live link, no buttons and no Danger zone`, async (page) => {
    await page.goto(`${origin}/tunnels/${id}`)
    const main = page.locator("main").first()
    await main.locator("dl").getByText(id, { exact: true }).waitFor()
    const liveLinks = await main.locator('a[href^="http"]').count()
    expect(liveLinks === 0, `found ${liveLinks} external link(s)`)
    const header = main.locator("[data-link-header]")
    expect((await header.locator("a[href^='http']").count()) === 0, "header has an external link")
    const headerButtons = await header
      .locator("button")
      .evaluateAll((all) => all.map((el) => el.getAttribute("aria-label")))
    expect(
      headerButtons.every((label) => label === "Ended"),
      `header has buttons: ${JSON.stringify(headerButtons)}`,
    )
    const outsideButtons = await main.locator("button").evaluateAll(
      (all, tunnelId) =>
        all
          .filter((el) => el.getAttribute("aria-label") !== "Ended")
          .filter((el) => !el.closest('[data-slot^="sidebar"], header'))
          .filter((el) => !el.closest("dl") || !el.textContent?.includes(tunnelId))
          .map((el) => el.textContent?.trim() || el.getAttribute("aria-label")),
      id,
    )
    expect(outsideButtons.length === 0, `unexpected buttons: ${JSON.stringify(outsideButtons)}`)
    const text = await main.innerText()
    expect(!/Danger zone|Delete tunnel|Stop tunnel|Make permanent|See requests/i.test(text), `page text: ${text}`)
  })
}

await step("search offers nothing to copy for ended lasting or temporary tunnels", async (page) => {
  await page.route("**/api/v1/search?*", (route) => {
    const url = new URL(route.request().url())
    const q = (url.searchParams.get("q") ?? "").toLowerCase()
    const all = [
      { id: "tunnel_e_lasting", name: "ended-docs", detail: "Ended", address: "" },
      { id: "tunnel_e0", name: "ended-reef-0", detail: "Ended", address: "" },
      {
        id: "tunnel_t1",
        name: "grafana",
        detail: "grafana.tunnel.example.test",
        address: "https://grafana.tunnel.example.test",
      },
    ].filter((item) => !q || `${item.name} ${item.detail} ${item.address}`.toLowerCase().includes(q))
    return route.fulfill({
      json: { data: { groups: all.length ? [{ type: "tunnel", items: all, more: false }] : [], failed: [] } },
    })
  })
  await page.goto(`${origin}/tunnels`)
  await page.waitForFunction(
    () =>
      /Mac|iPhone|iPad/.test(navigator.platform) ||
      [...document.querySelectorAll('button[aria-label="Search"] kbd')].some((key) => key.textContent === "Ctrl K"),
  )
  await page.keyboard.press("Control+k")
  const input = page.locator("[data-slot=command-input]")
  await input.and(page.locator(":focus")).waitFor()
  await page.keyboard.type("ended")
  await page.locator("[data-slot=command-list]:not([data-searching])").waitFor()
  await page.getByRole("option", { name: /ended-docs/ }).waitFor()
  await page.getByRole("option", { name: /ended-reef-0/ }).waitFor()
  for (const name of ["ended-docs", "ended-reef-0"]) {
    const label = await page.getByRole("option", { name: new RegExp(name) }).innerText()
    expect(label.includes("Ended") && !label.includes("tunnel.example.test"), `search result: ${label}`)
  }

  await input.fill("")
  await page.getByRole("option", { name: /^Copy an address or link/ }).click()
  await page.locator("[data-slot=command-list]:not([data-searching])").waitFor()
  await page.getByRole("option", { name: /grafana/ }).waitFor()
  expect((await page.getByRole("option", { name: /ended-docs/ }).count()) === 0, "ended lasting tunnel offered to copy")
  expect(
    (await page.getByRole("option", { name: /ended-reef-0/ }).count()) === 0,
    "ended temporary tunnel offered to copy",
  )
})

const offline = { id: "tunnel_t9", name: "offline-app", host: "offline-app.tunnel.example.test" }
const offlineMenu = ["Open in browser", "Copy address", "Details", "See requests", "Rename", "Pause", "Delete tunnel"]

await step("offline lasting tunnel: Live row keeps copyable address and full menu", async (page) => {
  await page.goto(`${origin}/tunnels`)
  const row = page.locator("main tbody tr").filter({ has: page.getByRole("link", { name: offline.name, exact: true }) })
  await row.waitFor()
  const links = await row.locator("a").evaluateAll((all) => all.map((el) => el.getAttribute("href")))
  expect(JSON.stringify(links) === JSON.stringify([`/tunnels/${offline.id}`]), `row links: ${JSON.stringify(links)}`)
  const address = row.locator("td").nth(1)
  expect((await address.getByRole("button", { name: `Copy ${offline.host}` }).count()) === 1, "missing copy button")

  await row.getByRole("button", { name: `Actions for ${offline.name}` }).click()
  await page.getByRole("menuitem", { name: "Details" }).waitFor()
  const dropdown = await menuItems(page)
  expect(JSON.stringify(dropdown) === JSON.stringify(offlineMenu), `row menu: ${JSON.stringify(dropdown)}`)
  await page.keyboard.press("Escape")
  await page.getByRole("menuitem").first().waitFor({ state: "detached" })

  await address.click({ button: "right" })
  await page.getByRole("menuitem", { name: "Details" }).waitFor()
  const contextMenu = await menuItems(page)
  expect(
    JSON.stringify(contextMenu) === JSON.stringify(offlineMenu),
    `right-click menu: ${JSON.stringify(contextMenu)}`,
  )
  await page.keyboard.press("Escape")
})

await step("offline lasting tunnel: page keeps live link, Pause and Danger zone", async (page) => {
  await page.goto(`${origin}/tunnels/${offline.id}`)
  const main = page.locator("main").first()
  await main.locator("dl").getByText(offline.id, { exact: true }).waitFor()
  const header = main.locator("[data-link-header]")
  const liveLink = header.getByRole("link", { name: offline.host, exact: true })
  expect((await liveLink.getAttribute("href")) === `https://${offline.host}`, "missing live link")
  expect((await header.getByRole("button", { name: "Pause", exact: true }).count()) === 1, "missing Pause button")
  expect(
    (await main.locator("[data-danger-zone]").getByRole("button", { name: "Delete", exact: true }).count()) === 1,
    "missing Danger zone",
  )
})

await browser.close()
process.exit(failed === 0 ? 0 : 1)
