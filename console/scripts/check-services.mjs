// Browser check for the Machines page's Services tab, a machine's Services tab and its front desk, against scripts/network-stub.mjs
// (run-network-checks.mjs starts it): the 127.100 address first and copied by a click or a key, ready commands, ports,
// publishing a port, host and subnet, a taken name, change port, rename, unpublish, a subnet's hosts, scan and one-click
// publish, wake, exit node, access, search, a phone's width, and how many requests a screen makes.
//   STATE=<storage state> CHROME=<Chromium> CONSOLE_ORIGIN=<console origin> [PW_MODULE=<playwright-core index.mjs>] node check-services.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { STATE, CHROME, CONSOLE_ORIGIN: origin } = process.env
for (const [name, value] of Object.entries({ STATE, CHROME, CONSOLE_ORIGIN: origin }))
  if (!value) throw new Error(`${name} is not set; see the header of check-services.mjs`)

let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${!ok && detail ? `  (${detail})` : ""}`)
}
const browser = await chromium.launch({ executablePath: CHROME })
const open = async (viewport) => {
  const context = await browser.newContext({ storageState: STATE, viewport, permissions: ["clipboard-read", "clipboard-write"] })
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  return page
}
const page = await open({ width: 1440, height: 900 })
const reads = []
page.on("request", (r) => r.url().includes("/api/v1/") && reads.push(`${r.method()} ${r.url().split("/api/v1/")[1]}`))
const seen = (locator) => locator.first().waitFor().then(() => true, () => false)
const gone = (locator) => locator.first().waitFor({ state: "detached" }).then(() => true, () => false)
const row = (name) => page.locator("section#services tbody tr", { has: page.getByRole("button", { name, exact: true }) })
const panel = page.locator("[data-slot=sheet-content]")
const dialog = page.locator("[data-slot=dialog-content]")
const button = (scope, name) => scope.getByRole("button", { name, exact: true })
const clipboard = () => page.evaluate(() => navigator.clipboard.readText())
const goto = (path) => page.goto(origin + path, { waitUntil: "networkidle", timeout: 60000 })
const closePanel = async () => {
  await page.keyboard.press("Escape")
  await gone(panel)
}
const menu = async (name, item) => {
  await button(page, `Actions for ${name}`).click()
  await page.getByRole("menuitem", { name: item }).click()
}

try {
  // The list: what the server rendered is not asked for again.
  await goto("/?tab=services")
  log(await seen(row("nas")), "the Services tab opens from its address")
  log(!reads.some((r) => /^GET services/.test(r)), "the first page of services comes with the HTML", reads.join(", "))
  const nas = await row("nas").innerText()
  log(nas.indexOf("127.100.128.7") > 0 && nas.indexOf("127.100.128.7") < nas.indexOf("nas.homelab.boats.example.test"), "the 127.100 address is shown before the name", nas)
  await button(row("nas"), "Copy 127.100.128.7").click()
  log((await clipboard()) === "127.100.128.7", "a click copies the address")
  await button(row("nas"), "Copy nas.homelab.boats.example.test").focus()
  await page.keyboard.press("Enter")
  log((await clipboard()) === "nas.homelab.boats.example.test", "Enter copies the name")
  log((await page.getByRole("button", { name: /^Copy 192\.168\./ }).count()) === 0, "a LAN address is never offered to copy")

  // A host's panel, opened from the keyboard.
  await button(row("nas"), "nas").focus()
  await page.keyboard.press("Enter")
  log(await seen(button(panel, "Copy ssh user@127.100.128.7")), "the host's panel has the ssh command")
  log(await seen(button(panel, "Copy psql -h 127.100.128.7 -U postgres")), "and psql, for its port 5432")
  log((await panel.getByRole("button", { name: "Open http://127.100.128.7:80" }).count()) === 1, "a web port opens in the browser")
  await panel.getByLabel("Ports to add").fill("8000-8100")
  await button(panel, "Add port").click()
  log(await seen(button(panel, "Remove port 8000-8100")), "a port range is added")
  await button(panel, "Remove port 8000-8100").click()
  log(await gone(button(panel, "Remove port 8000-8100")), "and removed")
  await button(panel, "Wake").click()
  log(await seen(page.getByText("homelab is waking nas")), "Wake asks the machine")
  await closePanel()

  // Publish a port; the same name for something else is refused in place.
  await button(page, "New service").click()
  await dialog.getByLabel("Port", { exact: true }).fill("8124")
  await dialog.getByLabel("Name").fill("app")
  await dialog.getByRole("button", { name: /All machines/ }).click()
  await button(dialog, "Publish").click()
  log(await seen(panel.getByText("Port 8124 on every machine")), "a port is published on every machine and opens")
  await closePanel()
  await menu("app", "Change port…")
  await dialog.getByLabel("Port").fill("8125")
  await button(dialog, "Save").click()
  log(await seen(row("app").getByText("8125", { exact: true })), "Change port changes it in place")
  await menu("app", "Rename…")
  await dialog.getByLabel("Name").fill("app2")
  await button(dialog, "Rename").click()
  log(await seen(row("app2")), "Rename changes the name")
  await menu("app2", "Unpublish…")
  await page.getByRole("alertdialog").getByRole("button", { name: "Unpublish" }).click()
  log(await gone(row("app2")), "Unpublish removes it")

  // Browsing through a machine is offered from the tab too, and listed there with how to use it.
  await button(page, "Offer a machine").click()
  await dialog.getByRole("button", { name: /Choose|machine/i }).last().click()
  await page.getByRole("option", { name: /homelab/ }).click()
  await dialog.getByRole("switch", { name: "Offer this machine as an exit node" }).click()
  log((await seen(dialog.getByText("pb exit use homelab"))) && (await seen(dialog.getByText("pb exit off"))), "New service offers a machine to browse through and says how")
  await page.keyboard.press("Escape")
  await gone(dialog)
  await button(page, "How to use homelab").click()
  log(await seen(dialog.getByText("SOCKS5")), "the tab lists it, with how to use it")
  await dialog.getByRole("switch", { name: "Offer this machine as an exit node" }).click()
  log(await seen(page.getByText("Browse through a machine")), "and it can stop being offered there")
  await page.keyboard.press("Escape")
  await gone(dialog)

  // A subnet: its hosts, one that was not found yet, and ssh to any of them.
  await button(row("office"), "office").click()
  log(await seen(button(panel, "Copy 127.100.128.64")), "a subnet lists its hosts with their addresses")
  log(await seen(panel.getByText("ssh user@<ip>.homelab.boats.example.test")), "and says how ssh reaches any host")
  await panel.getByPlaceholder("Search, or type an IP to add it").fill("192.168.2.9")
  log(await seen(panel.getByText("No hosts match")), "an IP outside the range is not offered")
  await panel.getByPlaceholder("Search, or type an IP to add it").fill("192.168.1.90")
  await button(panel, "Add host").click()
  log(await seen(button(panel, "Copy 127.100.128.90")), "a host in the range gets an address and opens")
  log(await seen(panel.getByText("ssh user@192.168.1.90.homelab.boats.example.test")), "with its own ssh name")
  await closePanel()

  // The machine's tab: scan, one-click publish, port check, exit node.
  await goto("/machines/m1/services")
  log((await row("grafana").count()) === 0 && (await seen(row("nas"))), "a machine's tab lists only its services")
  await button(page, "Scan").click()
  const found = (name) => page.locator("tbody tr", { hasText: name }).filter({ hasText: "192.168.1." }).last()
  log(await seen(page.getByText("Unnamed host")), "a scan lists the hosts, named and not")
  log((await page.locator("main").innerText()).match(/\bdevices?\b/i) === null, "nothing on the network is called a device")
  await button(page, "Publish Office Printer").click()
  log(await seen(found("Office Printer").getByRole("button", { name: /^Copy 127\.100\./ })), "one click publishes it, and its address is there")
  log(await seen(row("office-printer").getByText("631, checking…")), "its ports are being checked")
  log(await seen(row("office-printer").getByText("22, 80")), "and appear when the check ends")
  const exit = page.getByRole("switch", { name: "Offer this machine as an exit node" })
  await exit.click()
  log(await seen(page.getByText("pb exit use homelab")), "offering the exit node shows how to use it")
  log(!/all traffic/i.test(await page.locator("main").innerText()), "without claiming all traffic goes through it")
  await exit.click()
  log(await gone(page.getByText("pb exit use homelab")), "and it can stop being offered")
  await menu("office-printer", "Unpublish…")
  await page.getByRole("alertdialog").getByRole("button", { name: "Unpublish" }).click()
  log(await gone(row("office-printer")), "the published host is unpublished again")

  // Idle: nothing is polled once the scan and the port check are over (the machine's presence is).
  await page.waitForTimeout(1000)
  reads.length = 0
  await page.waitForTimeout(7000)
  log(!reads.some((r) => /services|discovered/.test(r)), "an idle tab does not ask for services", reads.join(", "))

  // A scan that finds nobody says what was tried and what to do, with no table headers above nothing.
  await page.route("**/machines/m1/discovered", (route) =>
    route.fulfill({ json: { data: { state: "done", warm: true, finished_at: new Date().toISOString(), items: [] } } }),
  )
  await button(page, "Scan again").click()
  log(await seen(page.getByText(/^No hosts found\. .*use Publish a service/)), "an empty scan says what was tried and what to do")
  log((await page.getByRole("columnheader", { name: "On its network" }).count()) === 0, "without table headers above nothing")
  await page.unroute("**/machines/m1/discovered")

  // Search lands in the right place.
  const land = async (words, option, check, step) => {
    await page.keyboard.press("Control+k")
    await page.keyboard.type(words)
    await page.getByRole("option", { name: option }).first().click()
    log(await check(), step)
  }
  const onServices = async () => (await page.waitForURL(/\/\?tab=services$/).then(() => true, () => false)) && seen(row("nas"))
  await land("port names", /^Services/, onServices, "searching port names opens Services")
  await land("subnet", /^Services/, onServices, "searching subnet opens Services")
  await land("publish", /^New service/, () => seen(dialog.getByText("New service")), "searching publish opens the dialog")
  await page.keyboard.press("Escape")
  await gone(dialog)
  for (const words of ["LAN", "wake"]) {
    await page.keyboard.press("Control+k")
    await page.keyboard.type(words)
    log(await seen(page.getByRole("option", { name: /^Scan a machine/ })), `searching ${words} offers a scan`)
    await page.keyboard.press("Escape")
  }
  await page.keyboard.press("Control+k")
  await page.keyboard.type("exit node")
  await page.getByRole("option", { name: /^Exit node/ }).click()
  await page.getByRole("option", { name: /homelab/ }).click()
  log(await page.waitForURL(/\/machines\/m1\/services#exit-node$/).then(() => true, () => false), "searching exit node opens the machine's")

  // Front desk on the machine page.
  await goto("/machines/m1")
  const desk = page.getByLabel("Front desk port")
  const heights = () => page.locator("main dl > div").evaluateAll((rows) => [...new Set(rows.map((row) => row.getBoundingClientRect().height))].join())
  await page.getByText("http on 8080").waitFor()
  const rest = await heights()
  log(!rest.includes(","), "every Details row has the same height", rest)
  await button(page, "Edit front desk").click()
  log((await heights()) === rest, "editing the front desk keeps the row's height", await heights())
  await desk.fill("8443")
  await desk.press("Escape")
  log(await seen(page.getByText("http on 8080")), "Escape cancels")
  log(await button(page, "Edit front desk").evaluate((el) => el === document.activeElement), "focus returns to the pencil")
  await page.keyboard.press("Enter")
  await desk.fill("70000")
  log((await desk.inputValue()) === "8080", "only a port can be typed")
  await desk.fill("")
  log(await button(page, "Save").isDisabled(), "an empty port cannot be saved")
  await desk.fill("8443")
  await desk.press("Enter")
  log(await seen(page.getByText("Front desk set to http on 8443")), "the front desk is saved")
  log((await seen(page.getByText("http on 8443", { exact: true }))) && (await heights()) === rest, "the saved value shows in the same row")

  // A team: someone else's service you may not reach, and the way to the rule.
  const { hostname } = new URL(origin)
  await page.context().addCookies([{ name: "pb-workspace", value: "acme", domain: hostname, path: "/" }])
  await goto("/?tab=services")
  log((await seen(row("db").getByText("No access"))) && (await row("nas").count()) === 0, "a team sees its own services, and which it can't reach")
  await button(row("db"), "db").click()
  await button(panel, "Allow access").click()
  await page.waitForURL(/\/access\?allow=/)
  log(await page.getByRole("textbox", { name: "Policy file" }).inputValue().then((text) => text.includes('"dst": ["service:homelab/db"]')), "Allow access opens the policy with its rule written")
  log(await button(page, "Review changes").isEnabled(), "unsaved until it is reviewed")

  // A phone: nothing is wider than the screen.
  const phone = await open({ width: 390, height: 844 })
  for (const path of ["/?tab=services", "/machines/m1/services"]) {
    await phone.goto(origin + path, { waitUntil: "networkidle", timeout: 60000 })
    const extra = await phone.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    log(extra <= 0, `${path} fits a phone`, `${extra}px wider`)
  }
  // Devices, Recipe machines and Services in one row, and the search and the tab's action in one line below.
  await phone.goto(origin + "/?tab=services", { waitUntil: "networkidle", timeout: 60000 })
  const bar = await phone.getByRole("tablist").evaluate((el) => ({ hidden: el.scrollWidth - el.clientWidth, tabs: el.children.length }))
  log(bar.hidden <= 0, "the tabs fit a phone", JSON.stringify(bar))
  const [search, action] = await Promise.all([phone.getByPlaceholder("Search services").boundingBox(), button(phone, "New service").boundingBox()])
  log(Math.abs(search.y + search.height / 2 - action.y - action.height / 2) < 4, "search and New service share a line on a phone", JSON.stringify({ search, action }))
} catch (error) {
  log(false, "the check ran to its end", String(error).slice(0, 600))
} finally {
  await browser.close()
}
process.exit(failed ? 1 : 0)
