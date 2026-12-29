// Browser check for the Machines page's Services tab, a machine's Services tab and its front desk, against scripts/network-stub.mjs
// (run-network-checks.mjs starts it): the name first, both copied by a click or a key, ready commands, ports,
// New service (what listens, the scan's devices and networks, the address as it changes, an exit node), change port,
// rename, unpublish, a subnet's devices, wake, the Type filter, access, search, a phone's width, and how many requests a screen makes.
//   STATE=<storage state> CHROME=<Chromium> CONSOLE_ORIGIN=<console origin> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<folder>] node check-services.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { STATE, CHROME, SHOTS, CONSOLE_ORIGIN: origin } = process.env
for (const [name, value] of Object.entries({ STATE, CHROME, CONSOLE_ORIGIN: origin }))
  if (!value) throw new Error(`${name} is not set; see the header of check-services.mjs`)

let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${!ok && detail ? `  (${detail})` : ""}`)
}
const browser = await chromium.launch({ executablePath: CHROME })
const open = async (viewport) => {
  const context = await browser.newContext({
    storageState: STATE,
    viewport,
    permissions: ["clipboard-read", "clipboard-write"],
  })
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  return page
}
const page = await open({ width: 1440, height: 900 })
const reads = []
page.on("request", (r) => r.url().includes("/api/v1/") && reads.push(`${r.method()} ${r.url().split("/api/v1/")[1]}`))
const seen = (locator) =>
  locator
    .first()
    .waitFor()
    .then(
      () => true,
      () => false,
    )
const gone = (locator) =>
  locator
    .first()
    .waitFor({ state: "detached" })
    .then(
      () => true,
      () => false,
    )
const row = (name) =>
  page.locator("section#services tbody tr", { has: page.getByRole("button", { name, exact: true }) })
const panel = page.locator("[data-slot=sheet-content]")
const dialog = page.locator("[data-slot=dialog-content]")
const button = (scope, name) => scope.getByRole("button", { name, exact: true })
const picture = (name) => SHOTS && page.screenshot({ path: `${SHOTS}/${name}.png`, animations: "disabled" })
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
  log(
    nas.indexOf("nas.homelab.boats.example.test") >= 0 &&
      nas.indexOf("nas.homelab.boats.example.test") < nas.indexOf("127.100.128.7"),
    "the name is shown before the 127.100 address",
    nas,
  )
  await button(row("nas"), "Copy 127.100.128.7").click()
  log((await clipboard()) === "127.100.128.7", "a click copies the address")
  await button(row("nas"), "Copy nas.homelab.boats.example.test").focus()
  await page.keyboard.press("Enter")
  log((await clipboard()) === "nas.homelab.boats.example.test", "Enter copies the name")
  log(
    (await page.getByRole("button", { name: /^Copy 192\.168\./ }).count()) === 0,
    "a LAN address is never offered to copy",
  )

  // A host's panel, opened from the keyboard.
  await button(row("nas"), "nas").focus()
  await page.keyboard.press("Enter")
  log(await seen(button(panel, "Copy ssh user@127.100.128.7")), "the host's panel has the ssh command")
  log(await seen(button(panel, "Copy psql -h 127.100.128.7 -U postgres")), "and psql, for its port 5432")
  log(
    (await panel.getByRole("button", { name: "Open http://127.100.128.7:80" }).count()) === 1,
    "a web port opens in the browser",
  )
  await panel.getByLabel("Ports to add").fill("8000-8100")
  await button(panel, "Add port").click()
  log(await seen(button(panel, "Remove port 8000-8100")), "a port range is added")
  await button(panel, "Remove port 8000-8100").click()
  log(await gone(button(panel, "Remove port 8000-8100")), "and removed")
  await button(panel, "Wake").click()
  log(
    (await seen(panel.getByText("Checking for nas…"))) && (await seen(panel.getByText("nas is on."))),
    "Wake asks the machine, and the panel says the device came on",
  )

  // Create tunnel opens the normal form for this device: its name stands, its port is typed, and nobody else can open it yet.
  await picture("service-tunnel-button")
  await button(panel, "Create tunnel").click()
  log(await gone(panel), "the panel closes when the form opens")
  await dialog.getByLabel("Port", { exact: true }).fill("80")
  log(
    (await seen(dialog.getByText("Only me"))) &&
      (await dialog.getByText("nas", { exact: true }).count()) === 1 &&
      (await button(dialog, "Choose machine").count()) === 0,
    "Create tunnel opens the form for the device, open to its owner only",
  )
  await picture("service-tunnel-web")
  await button(dialog, "TCP / UDP").click()
  await dialog.getByLabel("Port", { exact: true }).fill("22")
  log(await button(dialog, "Create tunnel").isEnabled(), "a device's TCP and UDP ports can be shared too")
  await picture("service-tunnel-port")

  // Over HTTPS a device shows a certificate it made itself: the form asks about it before it hands over the address.
  await button(dialog, "Web app").click()
  await dialog.getByLabel("Port", { exact: true }).fill("443")
  await button(dialog, "Create tunnel").click()
  log(
    (await seen(dialog.getByText("Trust the certificate of nas?"))) &&
      (await dialog.getByText(`sha256:${"ab".repeat(32)}`).count()) === 1 &&
      (await dialog.getByText("is live").count()) === 0,
    "a device's own certificate is asked about first",
  )
  await picture("service-tunnel-certificate")
  await button(dialog, "Trust this certificate").click()
  log(await seen(dialog.getByText("is live")), "and once trusted, the tunnel is live")
  await picture("service-tunnel-live")
  await button(dialog, "Done").click()
  await gone(dialog)

  // The panel is back with the tunnel in the place of the button.
  const address = "https://nas-443.tunnel.example.test"
  log(
    (await seen(panel.getByRole("link", { name: address, exact: true }))) &&
      (await button(panel, `Copy ${address}`).count()) === 1 &&
      (await button(panel, `Open ${address}`).count()) === 1 &&
      (await button(panel, "Create tunnel").count()) === 0,
    "the panel lists the service's tunnel: its address, copy and open",
    reads.filter((r) => r.includes("tunnels")).join(", "),
  )
  await picture("service-tunnels")
  await page.setViewportSize({ width: 390, height: 844 })
  await picture("service-tunnels-390")
  await page.setViewportSize({ width: 1440, height: 900 })
  await panel.getByRole("link", { name: address, exact: true }).click()

  // Another hostname of that tunnel: it starts under the workspace's own domain and leads to the same device.
  const add = button(page, "Add").first()
  await add.click()
  const field = dialog.getByLabel("Address", { exact: true })
  const port = dialog.getByLabel("Port", { exact: true })
  const domainIs = (name) => dialog.getByRole("button", { name: `Domain: ${name}` })
  const sent = () => page.waitForRequest((r) => r.method() === "POST" && r.url().includes("/tunnels/tun1/routes"))
  log(
    (await seen(domainIs("dev.example.test"))) &&
      (await port.inputValue()) === "443" &&
      (await button(dialog, "Service: nas").count()) === 1 &&
      (await dialog.getByLabel(/^Path/).count()) === 0,
    "Add starts under the own domain, at the device and port the tunnel has, without a path",
  )
  await picture("hostname-add")
  await page.setViewportSize({ width: 390, height: 844 })
  await picture("hostname-add-390")
  await page.setViewportSize({ width: 1440, height: 900 })
  await field.fill("*")
  const wildcard = sent()
  await button(dialog, "Add hostname").click()
  const all = (await wildcard).postDataJSON()
  log(
    all.host_match.hostname === "*.dev.example.test" &&
      all.origin.preserve_host === true &&
      all.origin.scheme === "https" &&
      all.origin.service.port === 443 &&
      all.origin.tls.verification === "pinned" &&
      !JSON.stringify(all).includes("192.168."),
    "a wildcard keeps the visitor's host, the service and its trusted certificate",
    JSON.stringify(all),
  )
  await gone(dialog)

  // The global domain takes a name of one's choice, never a wildcard; the tunnel's own address only with a path.
  await add.click()
  await domainIs("dev.example.test").click()
  await page.getByRole("menuitemradio", { name: "tunnel.example.test", exact: true }).click()
  await field.fill("*")
  log(await seen(dialog.getByText("Wildcards work on your own domains only.")), "a wildcard is refused there, with why")
  await field.fill("taken")
  log(await seen(dialog.getByText("This name is already taken.")), "a name somebody has is said to be taken")
  await field.fill("nas-443")
  log(await seen(dialog.getByText(/^This tunnel already answers at/)), "the tunnel's own address needs a path")
  await field.fill("")
  await button(dialog, "Add a path").click()
  await dialog.getByLabel(/^Path/).fill("/api")
  log(await seen(dialog.getByText("The tunnel’s own address.")), "with a path it may be the tunnel's own address")
  await picture("hostname-add-path")
  await dialog.getByLabel(/^Path/).fill("")
  await field.fill("jellyfin")
  await port.fill("8096")
  log(await seen(dialog.getByText("Available.")), "a free name is said to be free")
  const named = sent()
  await button(dialog, "Add hostname").click()
  const one = (await named).postDataJSON()
  log(
    one.host_match.type === "managed_exact" &&
      one.host_match.hostname === "jellyfin.tunnel.example.test" &&
      one.origin.scheme === "http" &&
      one.origin.service.port === 8096,
    "a name under the global domain is added to the tunnel",
    JSON.stringify(one),
  )
  await gone(dialog)
  await goto("/?tab=services")

  // New service asks for the machine first, then offers what listens there; the address follows every change.
  const chooseMachine = async (name) => {
    await button(dialog, "Choose machine").click()
    await page.getByRole("option", { name: new RegExp(name) }).click()
  }
  const shows = (address) => dialog.getByRole("button", { name: `Address: ${address}` })
  await button(page, "New service").click()
  log((await dialog.getByLabel("Port", { exact: true }).count()) === 0, "nothing is asked before the machine")
  await chooseMachine("homelab")
  const running = dialog.getByRole("group", { name: "Running" })
  log(
    (await seen(running.getByRole("button", { name: /postgres/ }))) &&
      (await running.getByRole("button").count()) === 3,
    "what listens is offered, once each, without what is published",
  )
  await running.getByRole("button", { name: /postgres/ }).click()
  log(
    (await dialog.getByLabel("Port", { exact: true }).inputValue()) === "5432" &&
      (await dialog.getByLabel("Name").inputValue()) === "postgres",
    "a click fills in the port and the name",
  )
  log(await seen(shows("postgres.homelab.boats.example.test")), "and shows the address it will have")
  await dialog.getByLabel("Port", { exact: true }).fill("8124")
  await dialog.getByLabel("Name").fill("app")
  await shows("app.homelab.boats.example.test").click()
  log(
    await seen(page.getByRole("menuitemradio", { name: /^app\.boats\.example\.test/ })),
    "the other addresses are written out",
  )
  await page.getByRole("menuitemradio", { name: /every machine/ }).click()
  log(await seen(shows("app.<any machine>.boats.example.test")), "and the one chosen is shown")
  await button(dialog, "Publish").click()
  log(await seen(panel.getByText("Port 8124 on every machine")), "a port is published on every machine and opens")
  await closePanel()
  await menu("app", "Change port")
  await dialog.getByLabel("Port").fill("8125")
  await button(dialog, "Save").click()
  log(await seen(row("app").getByText("8125", { exact: true })), "Change port changes it in place")
  await menu("app", "Rename")
  await dialog.getByLabel("Name").fill("app2")
  await button(dialog, "Rename").click()
  log(await seen(row("app2")), "Rename changes the name")
  await menu("app2", "Unpublish")
  await page.getByRole("alertdialog").getByRole("button", { name: "Unpublish" }).click()
  log(await gone(row("app2")), "Unpublish removes it")

  // A device is named without its machine unless the other name is chosen; every machine is an app's choice only.
  await button(page, "New service").click()
  await chooseMachine("homelab")
  await button(dialog, "Device").click()
  await dialog.getByLabel("IP or DNS name").fill("192.168.1.44")
  await dialog.getByLabel("Name", { exact: true }).fill("tv")
  log(await seen(shows("tv.boats.example.test")), "a device has the short name")
  await shows("tv.boats.example.test").click()
  log(await page.getByRole("menuitemradio", { name: /apps only/ }).isDisabled(), "and cannot be named on every machine")
  await page.getByRole("menuitemradio", { name: /^tv\.homelab\.boats/ }).click()
  log(await seen(shows("tv.homelab.boats.example.test")), "or the name under its machine")
  await button(dialog, "Cancel").click()

  // An app on another device: chosen under Runs on, named short or under the device, and it ends with the device.
  await menu("nas", "New app on it")
  const runsOn = (name) => dialog.getByRole("button", { name, exact: true })
  log(await seen(runsOn("nas")), "a device's menu opens New service with the app running on it")
  const openPorts = dialog.getByRole("group", { name: "Open ports" })
  log(
    (await seen(openPorts.getByRole("button", { name: /^Port 5432/ }))) && (await gone(running)),
    "its ports are offered",
  )
  await dialog.getByLabel("Port", { exact: true }).fill("8000")
  await dialog.getByLabel("Name", { exact: true }).fill("coolify")
  await shows("coolify.nas.homelab.boats.example.test").click()
  log(
    await seen(page.getByRole("menuitemradio", { name: /Under nas/ })),
    "the address under the device is said in words",
  )
  log((await page.getByRole("menuitemradio").count()) === 2, "beside the short name, and no other")
  await page.getByRole("menuitemradio", { name: /^coolify\.boats/ }).click()
  await runsOn("nas").click()
  await page.getByRole("option", { name: /raspberrypi/ }).click()
  log(
    await seen(openPorts.getByRole("button", { name: /^Port 8123/ })),
    "a device found in a network can be chosen too",
  )
  await dialog.getByLabel("Name", { exact: true }).fill("home")
  log(await seen(shows("home.homelab.boats.example.test")), "and its app is named under the machine")
  await runsOn("192.168.1.64").click()
  await page.getByRole("option", { name: /^nas/ }).click()
  await dialog.getByLabel("Port", { exact: true }).fill("8000")
  await dialog.getByLabel("Name", { exact: true }).fill("coolify")
  await button(dialog, "Publish").click()
  log(await seen(panel.getByText("App · Port 8000 on nas near homelab")), "it is published as an app and opens")
  await closePanel()
  await menu("coolify", "Change port")
  await dialog.getByLabel("Port").fill("8001")
  await button(dialog, "Save").click()
  log(await seen(row("coolify").getByText("Port 8001 on nas")), "Change port keeps it on the device")
  await menu("nas", "Unpublish")
  log(
    await seen(page.getByRole("alertdialog").getByText(/The app published on it ends too\./)),
    "unpublishing the device says its app ends",
  )
  await page.getByRole("alertdialog").getByRole("button", { name: "Cancel" }).click()
  await menu("coolify", "Unpublish")
  await page.getByRole("alertdialog").getByRole("button", { name: "Unpublish" }).click()
  await gone(row("coolify"))

  // An exit node is one more kind of service: offered in the dialog on submit, a row in the table, stopped from its panel.
  await button(page, "New service").click()
  await chooseMachine("homelab")
  await button(dialog, "Exit node").click()
  log(
    (await dialog.getByRole("switch").count()) === 0 && (await button(dialog, "Cancel").isVisible()),
    "an exit node has Cancel and one button, no switch",
  )
  await button(dialog, "Offer as exit node").click()
  log(
    (await seen(panel.getByText("pb exit use homelab"))) && (await seen(panel.getByText("pb exit off"))),
    "it opens with how to use it",
  )
  await button(panel, "App").click()
  const steps = (await panel.locator("dd").first().textContent()).replace(/\s+/g, " ")
  log(
    steps === "Paperboat app, then VPN on, then Exit node, then homelab",
    "on the app too, in words a screen reader says",
    steps,
  )
  log(!/[←-↓▸›]/.test(await panel.innerText()), "with icons between the steps, never text arrows")
  await closePanel()
  log(await seen(row("homelab").getByRole("img", { name: "Exit node" })), "it is a row of the one table")
  await button(page, "Filter").click()
  await page.getByRole("menuitemradio", { name: "Exit node" }).click()
  log((await gone(row("nas"))) && (await row("homelab").count()) === 1, "Type narrows the table to exit nodes")
  await button(page, "Remove Type filter").click()
  log(await seen(row("nas")), "and back")
  await button(row("homelab"), "homelab").click()
  await button(panel, "Stop offering").click()
  await page.getByRole("alertdialog").getByRole("button", { name: "Stop offering" }).click()
  log(await gone(row("homelab")), "and it can stop being offered there")
  await gone(panel)

  // A subnet: its hosts, one that was not found yet, and ssh to any of them.
  await button(row("office"), "office").click()
  log(await seen(button(panel, "Copy 127.100.128.64")), "a subnet lists its hosts with their addresses")
  log(
    await seen(panel.getByText("ssh user@192.168.1.20.homelab.ssh.example.test")),
    "and shows ssh by a device’s own IP",
  )
  await panel.getByPlaceholder("Search name or IP").fill("192.168.2.9")
  log(await seen(panel.getByText("No devices match")), "an IP outside the range is not offered")
  await panel.getByPlaceholder("Search name or IP").fill("192.168.1.90")
  await button(panel, "Add device").click()
  log(await seen(button(panel, "Copy 127.100.128.90")), "a host in the range gets an address and opens")
  log(await seen(panel.getByText("ssh user@192.168.1.90.homelab.ssh.example.test")), "with its own ssh name")
  await closePanel()

  // The laptop is in another network: said in the list and in the panel, until its manager says this is the one.
  await page.evaluate(() =>
    fetch("/api/v1/services/svc3?workspace=personal", {
      method: "PATCH",
      headers: { "content-type": "application/json" },
      body: JSON.stringify({ elsewhere: true }),
    }),
  )
  await goto("/?tab=services")
  log(await seen(row("office").getByText("In another network")), "a network the machine is not in says so in the list")
  await button(row("office"), "office").click()
  log(await seen(panel.getByText(/^homelab is in another network now\./)), "and in its panel")
  await button(panel, "This is its network").click()
  log(await gone(panel.getByText(/^homelab is in another network now\./)), "a replaced router is confirmed there")
  await closePanel()

  // The machine's tab: the same dialog without the machine; a scan, a device from it, its port check.
  await goto("/machines/m1/services")
  log((await row("grafana").count()) === 0 && (await seen(row("nas"))), "a machine's tab lists only its services")
  await button(page, "New service").click()
  log(await seen(dialog.getByText("New service on homelab")), "New service there is for that machine")
  await button(dialog, "Device").click()
  await button(dialog, "Scan").click()
  log(await seen(dialog.getByText("Looking around.")), "a scan says it is running")
  log(await seen(dialog.getByRole("button", { name: /^Network device/ })), "and lists the devices, named and not")
  log(await seen(dialog.getByRole("button", { name: "Copy 127.100.128.7" })), "one that is published shows its address")
  await dialog.getByRole("button", { name: /^Office Printer/ }).click()
  log(
    (await dialog.getByLabel("IP or DNS name").inputValue()) === "192.168.1.31" &&
      (await dialog.getByLabel("Name", { exact: true }).inputValue()) === "office-printer",
    "a click fills in its address and name",
  )
  await button(dialog, "Network").click()
  await dialog.getByRole("group", { name: "Networks" }).waitFor()
  log(await seen(dialog.getByText("192.168.1.0/24")), "the scan's networks are offered too")
  await dialog.getByLabel("Range").fill("192.168.31.0/24")
  log(
    await seen(dialog.getByText("192.168.31.10.homelab.boats.example.test")),
    "a network shows an example address made from its range",
  )
  await button(dialog, "Device").click()
  await dialog.getByRole("button", { name: /^Office Printer/ }).click()
  await button(dialog, "Publish").click()
  log(await seen(panel.getByText("Device · 192.168.1.31 near homelab")), "the device is published and opens")
  await closePanel()
  log(await seen(row("office-printer").getByText("631, checking…")), "its ports are being checked")
  log(await seen(row("office-printer").getByText("22, 80")), "and appear when the check ends")
  await menu("office-printer", "Unpublish")
  await page.getByRole("alertdialog").getByRole("button", { name: "Unpublish" }).click()
  log(await gone(row("office-printer")), "the published device is unpublished again")

  // Idle: nothing is polled once the scan and the port check are over (the machine's presence is).
  await page.waitForTimeout(1000)
  reads.length = 0
  await page.waitForTimeout(7000)
  log(
    !reads.some((r) => /services|discovered|listening/.test(r)),
    "an idle tab does not ask for services",
    reads.join(", "),
  )

  // A scan that finds nobody says what to do.
  await page.route(/\/machines\/m1\/discovered(\?|$)/, (route) =>
    route.fulfill({ json: { data: { state: "done", warm: true, finished_at: new Date().toISOString(), items: [] } } }),
  )
  await button(page, "New service").click()
  await button(dialog, "Device").click()
  log(await seen(dialog.getByText(/^Nothing found\. .*type its address below/)), "an empty scan says what to do")
  await button(dialog, "Cancel").click()
  await gone(dialog)
  await page.unroute(/\/machines\/m1\/discovered(\?|$)/)

  // Search lands in the right place.
  const land = async (words, option, check, step) => {
    await page.keyboard.press("Control+k")
    await page.keyboard.type(words)
    await page.getByRole("option", { name: option }).first().click()
    log(await check(), step)
  }
  const onServices = async () =>
    (await page.waitForURL(/\/\?tab=services$/).then(
      () => true,
      () => false,
    )) && seen(row("nas"))
  await land("port names", /^Services/, onServices, "searching port names opens Services")
  await land("subnet", /^Services/, onServices, "searching subnet opens Services")
  await land(
    "publish",
    /^New service/,
    () => seen(dialog.getByText("New service")),
    "searching publish opens the dialog",
  )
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
  await page.getByRole("option", { name: /^Exit node…/ }).click()
  await page.getByRole("option", { name: /homelab/ }).click()
  log(await seen(button(dialog, "Offer as exit node")), "searching exit node offers the machine")
  await button(dialog, "Cancel").click()
  await gone(dialog)

  // Front desk on the machine page.
  await goto("/machines/m1")
  const desk = page.getByLabel("Front desk port")
  const heights = () =>
    page
      .locator("main dl > div")
      .evaluateAll((rows) => [...new Set(rows.map((row) => row.getBoundingClientRect().height))].join())
  await page.getByText("http on 8080").waitFor()
  const rest = await heights()
  log(!rest.includes(","), "every Details row has the same height", rest)
  await button(page, "Edit front desk").click()
  log((await heights()) === rest, "editing the front desk keeps the row's height", await heights())
  await desk.fill("8443")
  await desk.press("Escape")
  log(await seen(page.getByText("http on 8080")), "Escape cancels")
  log(
    await button(page, "Edit front desk").evaluate((el) => el === document.activeElement),
    "focus returns to the pencil",
  )
  await page.keyboard.press("Enter")
  await desk.fill("70000")
  log((await desk.inputValue()) === "8080", "only a port can be typed")
  await desk.fill("")
  log(await button(page, "Save").isDisabled(), "an empty port cannot be saved")
  await desk.fill("8443")
  await desk.press("Enter")
  log(await seen(page.getByText("Front desk set to http on 8443")), "the front desk is saved")
  log(
    (await seen(page.getByText("http on 8443", { exact: true }))) && (await heights()) === rest,
    "the saved value shows in the same row",
  )

  // A team: someone else's service you may not reach, and the way to the rule.
  const { hostname } = new URL(origin)
  await page.context().addCookies([{ name: "pb-workspace", value: "acme", domain: hostname, path: "/" }])
  await goto("/?tab=services")
  log(
    (await seen(row("db").getByText("No access"))) && (await row("nas").count()) === 0,
    "a team sees its own services, and which it can't reach",
  )
  await button(row("db"), "db").click()
  await button(panel, "Allow access").click()
  await page.waitForURL(/\/access\?allow=/)
  log(
    await page
      .getByRole("textbox", { name: "Policy file" })
      .inputValue()
      .then((text) => text.includes('"dst": ["service:homelab/db"]')),
    "Allow access opens the policy with its rule written",
  )
  log(await button(page, "Review changes").isEnabled(), "unsaved until it is reviewed")

  // A team's scan asks for that workspace, so Personal's published names are not shown as published there.
  reads.length = 0
  await goto("/machines/m1/services")
  await button(page, "New service").click()
  await button(dialog, "Device").click()
  log(
    (await seen(dialog.getByRole("button", { name: /^nas/ }))) &&
      (await dialog.getByRole("button", { name: "Copy 127.100.128.7" }).count()) === 0,
    "a team's scan does not show Personal's published names",
  )
  log(
    reads.includes("GET machines/m1/discovered?workspace=acme"),
    "the scan read sends the team workspace",
    reads.filter((r) => r.includes("discovered")).join(", "),
  )
  await button(dialog, "Cancel").click()
  await gone(dialog)

  // A phone: nothing is wider than the screen.
  const phone = await open({ width: 390, height: 844 })
  for (const path of ["/?tab=services", "/machines/m1/services"]) {
    await phone.goto(origin + path, { waitUntil: "networkidle", timeout: 60000 })
    const extra = await phone.evaluate(() => document.documentElement.scrollWidth - innerWidth)
    log(extra <= 0, `${path} fits a phone`, `${extra}px wider`)
  }
  // Machines, From recipes and Services in one row; below, the search on its own line as on every list with a filter, then
  // Filter and the tab's action in one line.
  await phone.goto(origin + "/?tab=services", { waitUntil: "networkidle", timeout: 60000 })
  const bar = await phone
    .getByRole("tablist")
    .evaluate((el) => ({ hidden: el.scrollWidth - el.clientWidth, tabs: el.children.length }))
  log(bar.hidden <= 0, "the tabs fit a phone", JSON.stringify(bar))
  const [filter, action] = await Promise.all([
    button(phone, "Filter").boundingBox(),
    button(phone, "New service").boundingBox(),
  ])
  log(
    Math.abs(filter.y + filter.height / 2 - action.y - action.height / 2) < 4,
    "Filter and New service share a line on a phone",
    JSON.stringify({ filter, action }),
  )
} catch (error) {
  log(false, "the check ran to its end", String(error).slice(0, 600))
} finally {
  await browser.close()
}
process.exit(failed ? 1 : 0)
