// Browser check: tunnels are created completely from the console (web, at a chosen name, on your domain, ending by themselves,
// TCP and UDP; what the Free plan has no room for is offered privately), a temporary one's access changes in place and it is
// made permanent, and Tunnels lists all: filters, counts, copying an address, opening a row, the picked machine. Runs against scripts/pages-stub.mjs (it creates and changes things):
//   ORIGIN=http://127.0.0.1:3171 PW_MODULE=... PW_CHROMIUM=... node scripts/check-new-links.mjs [shots dir]
//   VIEW=phone-dark   that one alone, to run the four at once, each against a stub of its own
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.argv[2]
if (shots) mkdirSync(shots, { recursive: true })
let failed = 0
const pass = (name, ok, note = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"} ${name}${note ? ` — ${note}` : ""}`)
}
const views = [
  { name: "desktop", viewport: { width: 1440, height: 900 } },
  { name: "phone", viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true },
]
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
for (const { name: view, ...device } of views)
  for (const colorScheme of ["light", "dark"]) {
    const at = `${view}-${colorScheme}`
    if (process.env.VIEW && process.env.VIEW !== at) continue
    const context = await browser.newContext({ ...device, colorScheme, reducedMotion: "reduce" })
    await context.addCookies([
      { name: "pb-dev-session", value: "rows", url: origin },
      { name: "pb-workspace", value: "personal", url: origin },
    ])
    await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin })
    const page = await context.newPage()
    page.setDefaultTimeout(20_000)
    const shot = async (name) => {
      if (!shots) return
      await page.waitForTimeout(300) // colours fade in
      await page.screenshot({ path: `${shots}/${name}-${at}.png` })
    }
    const dialog = page.getByRole("dialog")
    const written = (method, path) =>
      page.waitForRequest((request) => request.method() === method && path.test(new URL(request.url()).pathname))
    try {
      const start = () => page.getByRole("button", { name: "New tunnel" }).filter({ visible: true }).first().click()
      const [port, address] = [dialog.locator("#tunnel-port"), dialog.locator("#tunnel-address")]
      const pick = async (field, item) => {
        await dialog.getByRole("button", { name: field }).click()
        await page.getByRole("menuitemradio", { name: item, exact: typeof item === "string" }).click()
      }
      const submit = dialog.getByRole("button", { name: "Create tunnel" })
      const creation = /\/machines\/[^/]+\/tunnels$/
      await page.goto(`${origin}/tunnels`)
      await start()
      await port.waitFor()
      const asked = (await dialog.locator("[data-slot=field-label]").allInnerTexts()).map((text) => text.trim())
      pass(
        `${at}: what it asks, in order`,
        asked.join() === "Forwards to,Port,Who can open it,Address,Keep it running",
        asked.join(),
      )
      await shot("tunnel-new")
      await submit.click()
      pass(
        `${at}: Create says a port is missing and goes there`,
        (await dialog.getByText("Enter a port").count()) === 1 &&
          (await port.evaluate((e) => e === document.activeElement)),
      )
      await address.fill("grafana")
      await dialog.getByText("already taken").waitFor()
      pass(`${at}: a taken address is said while typing`, (await address.getAttribute("aria-invalid")) === "true")
      const name = `my-app-${at}`
      await address.fill(name)
      await dialog.getByText("Available.").waitFor()
      await port.fill("8080")
      const [request] = await Promise.all([written("POST", creation), submit.click()])
      const sent = request.postDataJSON()
      pass(
        `${at}: the machine is asked for the tunnel at that address`,
        sent.name === name &&
          sent.subdomain === name &&
          !("expires_at" in sent) &&
          sent.access_mode === "private" &&
          sent.workspace === "personal" &&
          sent.origin.address === "localhost:8080",
        JSON.stringify(sent),
      )
      await dialog.getByText(`${name} is live`).waitFor()
      const live = await dialog.innerText()
      pass(
        `${at}: the address and who can open it are shown`,
        live.includes(`${name}.tunnel.example.test`) && /can open it/.test(live),
        live.replace(/\s+/g, " "),
      )
      await shot("tunnel-live")
      await dialog.getByRole("button", { name: "Done" }).click()
      pass(`${at}: the list has it`, (await page.getByRole("link", { name }).count()) > 0)

      for (const [label, ok] of [
        ["docs", true],
        ["taken", false],
      ]) {
        await start()
        await port.fill("8080")
        await pick(/^Keep it running/, "8 hours")
        await pick(/^Domain/, "example.test")
        await address.fill(label)
        if (ok) await shot("tunnel-new-own")
        const [limited, bound] = await Promise.all([
          written("POST", creation),
          written("POST", /\/tunnels\/[^/]+\/domains$/),
          submit.click(),
        ])
        const hours = (Date.parse(limited.postDataJSON().expires_at) - Date.now()) / 3_600_000
        pass(`${at}: the time limit is sent (${label})`, hours > 7.9 && hours <= 8, String(hours))
        pass(
          `${at}: the domain is added to its route (${label})`,
          bound.postDataJSON().hostname === `${label}.example.test` && Boolean(bound.postDataJSON().route_id),
          bound.postData(),
        )
        await dialog.getByText(/is live$/).waitFor()
        const said = (await dialog.innerText()).replace(/\s+/g, " ")
        pass(
          `${at}: ${ok ? "the second address is named" : "the tunnel is there, and why its domain is not"}`,
          ok
            ? said.includes("Also at docs.example.test")
            : /is created, but taken\.example\.test wasn’t added to it\. taken\.example\.test is used by another tunnel/.test(
                said,
              ),
          said,
        )
        await shot(ok ? "tunnel-own-live" : "tunnel-own-refused")
        await dialog.getByRole("button", { name: "Done" }).click()
      }

      // The Free plan has no public TCP or UDP: instead of a form, the machine's own address, which works already.
      await start()
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      await dialog.getByText("There is nothing to create").waitFor()
      const free = (await dialog.locator("[data-slot=field-label]").allInnerTexts()).map((text) => text.trim())
      pass(
        `${at}: Free asks for a machine and a port only`,
        free.join() === "Machine,Port,Address" && (await submit.count()) === 0,
        free.join(),
      )
      await port.fill("22")
      pass(
        `${at}: a port private access does not cover says so`,
        (await dialog.getByText("Private access starts at port 1024").count()) === 1,
      )
      await port.fill("25565")
      await dialog.getByRole("button", { name: "Copy 127.100.1.1:25565" }).click()
      pass(
        `${at}: the private address copies itself`,
        (await page.evaluate(() => navigator.clipboard.readText())) === "127.100.1.1:25565",
      )
      await dialog.getByRole("button", { name: "Copy 100.127.1.1:25565" }).click()
      pass(
        `${at}: so does the phone's`,
        (await page.evaluate(() => navigator.clipboard.readText())) === "100.127.1.1:25565",
      )
      pass(
        `${at}: what opens it to anyone is one line`,
        (await dialog.getByRole("link", { name: "Pro", exact: true }).count()) === 1 &&
          (await dialog.getByRole("link", { name: "your own edge" }).count()) === 1,
      )
      await shot("ports-free")
      await dialog.getByRole("button", { name: "Done" }).click()

      await context.addCookies([{ name: "pb-dev-session", value: "pro", url: origin }])
      await page.goto(`${origin}/tunnels`)
      await start()
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      pass(
        `${at}: both protocols are chosen to begin with`,
        (await dialog.getByRole("button", { name: "Protocol: Both" }).count()) === 1,
      )
      await port.fill("5432")
      pass(
        `${at}: a database's port is TCP alone, with a warning`,
        (await dialog.getByRole("button", { name: "Protocol: TCP" }).count()) === 1 &&
          (await dialog.getByText("PostgreSQL on 5432 will be open to everyone.").count()) === 1,
      )
      const ports = (await dialog.locator("[data-slot=field-label]").allInnerTexts()).map((text) => text.trim())
      pass(
        `${at}: no hostname or domain is offered, with a domain of yours either`,
        ports.join() === "Forwards to,Protocol,Port,Keep it running" &&
          (await dialog.getByRole("button", { name: /^Domain/ }).count()) === 0,
        ports.join(),
      )
      await shot("ports-new")
      await pick(/^Protocol/, "UDP")
      await port.fill("53")
      await submit.click()
      await dialog.getByText("often abused to flood other people").waitFor()
      const anyway = dialog.getByRole("button", { name: "Share anyway" })
      pass(
        `${at}: an often abused UDP service asks first`,
        (await anyway.isEnabled()) && (await dialog.getByText("Reference:").count()) === 0,
      )
      await shot("tunnel-udp-confirm")
      await port.fill("19132")
      pass(`${at}: another port takes the question back`, await submit.isEnabled())
      await port.fill("53")
      const [confirmed] = await Promise.all([written("POST", creation), anyway.click()])
      const sentUdp = confirmed.postDataJSON()
      pass(
        `${at}: the yes is sent`,
        sentUdp.origin.scheme === "udp" &&
          sentUdp.origin.acknowledge_abuse_risk === true &&
          sentUdp.access_mode === "public",
        JSON.stringify(sentUdp),
      )
      await dialog.getByRole("button", { name: "Done" }).click()

      // Both on one tunnel: one request, one public port, at the one address its region has.
      const region = "eu.tunnel.example.test"
      await start()
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      await port.fill("25565")
      const [both] = await Promise.all([written("POST", creation), submit.click()])
      const sentBoth = both.postDataJSON()
      const game = sentBoth.name
      pass(
        `${at}: TCP and UDP are one request, without a name on a domain`,
        sentBoth.origin.scheme === "tcp" &&
          sentBoth.udp_origin?.address === sentBoth.origin.address &&
          !("own_domain" in sentBoth) &&
          !("subdomain" in sentBoth),
        JSON.stringify(sentBoth),
      )
      // Without an address yet: says so, and the address comes once it is ready.
      const pending = async (route) => {
        const answer = await (await route.fetch()).json()
        await route.fulfill({
          json: { ...answer, data: { ...answer.data, stable_endpoint: "", summary_code: "region_down" } },
        })
      }
      const one = /\/api\/v1\/tunnels\/tunnel_new\d+$/
      await page.route(one, pending)
      await dialog.getByText("The tunnel’s address appears here and on its page once it is ready.").waitFor()
      await shot("ports-checking")
      await page.unroute(one, pending)
      const whole = dialog.getByText(`${region}:24567`)
      await whole.waitFor()
      pass(
        `${at}: the whole address is readable`,
        await whole.evaluate((e) => e.parentElement.scrollWidth <= e.parentElement.clientWidth),
      )
      pass(
        `${at}: it is live at once, with nothing to open`,
        /is live/.test(await dialog.innerText()) && (await dialog.getByRole("button", { name: "Open" }).count()) === 0,
      )
      await shot("ports-live")
      await dialog.getByRole("button", { name: "Done" }).click()
      const rows = page.locator("main tbody tr").filter({ visible: true })
      const named = (name) => rows.filter({ has: page.getByRole("link", { name, exact: true }) })
      pass(`${at}: the list has them as one tunnel`, (await named(game).filter({ hasText: "TCP + UDP" }).count()) === 1)

      // Its page: the one address on top with its copy button, no list of hostnames and nothing to add.
      const main = page.locator("main").first()
      const times = (text, part) => text.split(part).length - 1
      const read = async () => (await main.innerText()).replace(/\s+/g, " ")
      const cut = () =>
        main
          .getByText(/:\d+$/)
          .filter({ visible: true })
          .evaluateAll((all) =>
            all
              .filter((e) => e.scrollWidth > e.clientWidth + 1 && getComputedStyle(e).display !== "inline")
              .map((e) => e.innerText)
              .join(),
          )
      const change = main.getByRole("button", { name: "Change where it leads" }).filter({ visible: true })
      await page.route(one, pending)
      await named(game).getByRole("link").first().click()
      await change.waitFor()
      await main.getByText("Region is down").filter({ visible: true }).waitFor()
      pass(
        `${at}: without an address yet the page says why, and copies nothing`,
        /Region is down/.test(await read()) &&
          (await main
            .getByRole("button", { name: /^Copy address/ })
            .filter({ visible: true })
            .count()) === 0,
        await read(),
      )
      await shot("port-page-checking")
      await page.unroute(one, pending)
      await main.getByRole("button", { name: "Copy address" }).filter({ visible: true }).waitFor()
      const said = await read()
      pass(
        `${at}: a port's page shows its one address once`,
        times(said, `${region}:24567`) === 1 && times(said, "example.test") === 1,
        said,
      )
      pass(
        `${at}: it has no hostnames, nothing to add, and nobody to choose`,
        !/hostnames|TCP and UDP|Who can open it/i.test(said) &&
          (await main
            .getByRole("button", { name: /^(Add|Change address)/ })
            .filter({ visible: true })
            .count()) === 0 &&
          said.includes("IP rules"),
        said,
      )
      await main.getByRole("button", { name: "Copy address" }).filter({ visible: true }).click()
      const clipped = await main.locator("dl dd").evaluateAll((all) =>
        all
          .flatMap((dd) => [dd, ...dd.querySelectorAll("*")])
          .filter((e) => e.clientWidth && e.scrollWidth > e.clientWidth + 1)
          .map((e) => e.textContent)
          .join(),
      )
      pass(`${at}: no line in Details is cut off`, clipped === "", clipped)
      pass(
        `${at}: the address copies itself`,
        (await page.evaluate(() => navigator.clipboard.readText())) === `${region}:24567`,
      )
      await shot("port-page")
      const rowWrites = []
      page.on("request", (request) => {
        if (["PATCH", "DELETE", "POST"].includes(request.method()) && /\/tunnels\//.test(request.url()))
          rowWrites.push([request.method(), new URL(request.url()).pathname.split("/").at(-2), request.postDataJSON()])
      })
      await change.click()
      pass(
        `${at}: changing where it leads asks only where it leads`,
        (await dialog.locator("[data-slot=field-label]").allInnerTexts()).join() === "Forwards to,Port" &&
          (await dialog.getByRole("heading").innerText()) === "Edit port",
      )
      await shot("port-edit")
      await dialog.locator("#hostname-service").fill("25566")
      await dialog.getByRole("button", { name: "Save" }).click()
      await dialog.waitFor({ state: "detached" })
      pass(
        `${at}: Edit sends both to the new port`,
        rowWrites.map(([, , body]) => `${body.origin.scheme} ${body.origin.address}`).join() ===
          "udp localhost:25566,tcp localhost:25566",
        JSON.stringify(rowWrites),
      )
      await main.getByText("TCP + UDP localhost:25566").filter({ visible: true }).first().waitFor()

      // A website with a port: its hostnames are the website's, the port's address stands on its own.
      const site = `site-${at}`
      await page.goto(`${origin}/tunnels`)
      await start()
      await port.fill("8080")
      await pick(/^Who can open it/, /^Anyone/)
      await address.fill(site)
      await Promise.all([written("POST", creation), submit.click()])
      await dialog.getByText(`${site} is live`).waitFor()
      await dialog.getByRole("button", { name: "Done" }).click()
      await named(site).getByRole("link").first().click()
      await main.getByText("Public hostnames", { exact: true }).filter({ visible: true }).waitFor()
      pass(`${at}: a website alone has no port section`, !/TCP and UDP/.test(await read()))
      await main.getByRole("button", { name: "Add", exact: true }).filter({ visible: true }).click()
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      await dialog.locator("#hostname-service").fill("25565")
      const adding = (await dialog.locator("[data-slot=field-label]").allInnerTexts()).join()
      pass(
        `${at}: a port is added without a hostname`,
        adding === "Forwards to,Port,Protocol" && (await dialog.getByRole("heading").innerText()) === "Add a port",
        adding,
      )
      await shot("port-add")
      rowWrites.length = 0
      await dialog.getByRole("button", { name: "Add port" }).click()
      await dialog.waitFor({ state: "detached" })
      pass(
        `${at}: both protocols are sent, and no domain`,
        rowWrites
          .map(([method, kind, body]) => `${method} ${kind} ${body.protocol} ${body.host_match.type}`)
          .join()
          .replaceAll(/tunnel_new\d+/g, "tunnel") === "POST tunnel tcp managed_exact,POST tunnel udp managed_exact",
        JSON.stringify(rowWrites),
      )
      const at24570 = `${region}:24570`
      const lines = main.getByRole("button", { name: `Copy ${at24570}` }).filter({ visible: true })
      await lines.first().waitFor()
      const mixed = await read()
      pass(
        `${at}: the port's address is apart from the website's hostnames`,
        times(mixed, at24570) === 1 &&
          mixed.indexOf("Public hostnames") < mixed.indexOf("TCP and UDP") &&
          mixed.indexOf("TCP and UDP") < mixed.indexOf(at24570) &&
          mixed.includes("Who can open it"),
        mixed,
      )
      pass(`${at}: no address is cut off before its port`, (await cut()) === "", await cut())
      await shot("mixed-page")

      // What is done to a row of both protocols is done to both.
      const act = async (item) => {
        await main
          .getByRole("button", { name: `Actions for ${at24570}` })
          .filter({ visible: true })
          .first()
          .click()
        await page.getByRole("menuitem", { name: item }).click()
      }
      const offs = main.locator('[aria-label="Off"]').filter({ visible: true })
      rowWrites.length = 0
      await act("Turn off")
      await offs.first().waitFor()
      pass(
        `${at}: Turn off switches both off`,
        rowWrites.length === 2 &&
          rowWrites.every(([method, , body]) => method === "PATCH" && body.desired_state === "disabled"),
        JSON.stringify(rowWrites),
      )
      await act("Turn on")
      await offs.first().waitFor({ state: "detached" })
      // UDP refused: nothing has changed. TCP refused after it: the two are shown apart, each as it is.
      let refuse = 1
      const failing = (route) =>
        route.request().method() === "PATCH" && --refuse === 0
          ? route.fulfill({ status: 503, json: { error: { code: "unavailable", message: "Not now." } } })
          : route.continue()
      await page.route(/\/routes\/r\d+_/, failing)
      await act("Turn off")
      await page.getByText("Couldn’t change the port").first().waitFor()
      pass(
        `${at}: when the first is refused, nothing has changed`,
        (await lines.count()) === 1 && (await offs.count()) === 0,
      )
      refuse = 2
      await act("Turn off")
      await offs.first().waitFor()
      const menus = await main
        .getByRole("button", { name: /^Actions for eu\.tunnel/ })
        .filter({ visible: true })
        .evaluateAll((all) =>
          all
            .map((e) => e.getAttribute("aria-label"))
            .sort()
            .join(),
        )
      pass(
        `${at}: when only one goes off, the two can be told apart, their menus too`,
        (await lines.count()) === 2 &&
          (await offs.count()) === 1 &&
          menus === `Actions for ${at24570} (TCP),Actions for ${at24570} (UDP)` &&
          (await main
            .getByText(/^(TCP|UDP)$/)
            .filter({ visible: true })
            .count()) === (at.startsWith("phone") ? 2 : 0),
        menus,
      )
      await shot("port-page-apart")
      await page.unroute(/\/routes\/r\d+_/, failing)
      await main
        .getByRole("button", { name: `Actions for ${at24570} (UDP)` })
        .filter({ visible: true })
        .click()
      await page.getByRole("menuitem", { name: "Turn on" }).click()
      await offs.first().waitFor({ state: "detached" })
      rowWrites.length = 0
      await act("Remove port")
      await page.getByRole("alertdialog").getByRole("button", { name: "Remove port" }).click()
      await page.getByRole("alertdialog").waitFor({ state: "detached" })
      await lines.first().waitFor({ state: "detached" })
      pass(
        `${at}: Remove takes both away, and the website stays`,
        rowWrites.length === 2 &&
          rowWrites.every(([method, kind]) => method === "DELETE" && kind === "routes") &&
          (await read()).includes(`${site}.tunnel.example.test`),
        JSON.stringify(rowWrites),
      )
      page.removeAllListeners("request")

      // On your own edges in several regions, a TCP or UDP tunnel also says where it enters; a web one never does.
      await context.addCookies([{ name: "pb-dev-session", value: "own", url: origin }])
      await page.goto(`${origin}/tunnels`)
      await start()
      await port.fill("25565")
      const where = dialog.getByRole("button", { name: /^Region/ })
      pass(`${at}: a web tunnel has no region to choose`, (await where.count()) === 0)
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      await dialog.getByRole("button", { name: "Region: Amsterdam" }).waitFor()
      await where.click()
      pass(
        `${at}: an offline region cannot be chosen`,
        (await page.getByRole("menuitemradio", { name: /New York.*Offline/s }).getAttribute("aria-disabled")) ===
          "true",
      )
      await shot("ports-region")
      await page.keyboard.press("Escape")
      // On own nodes every port uses <region>.<own domain>; without a ready domain creation is refused.
      await port.fill("25573")
      await submit.click()
      await dialog.getByText(/need a domain of your own/).waitFor()
      pass(
        `${at}: missing domain refusal shows server message and Open Domains link`,
        (await dialog.getByRole("link", { name: "Open Domains" }).getAttribute("href")) === "/network/domains#domains",
      )
      await shot("ports-domain-refusal")
      for (const [name, id, host, kind] of [
        ["Amsterdam", "reg_ams", "ams.apps.example.test", "ams"],
        ["Delhi", "reg_del", "del.apps.example.test", "del"],
      ]) {
        if (kind === "del") {
          await page.goto(`${origin}/tunnels`)
          await start()
          await dialog.getByRole("button", { name: "TCP / UDP" }).click()
        }
        await where.click()
        await page.getByRole("menuitemradio", { name: new RegExp(name) }).click()
        await port.fill(kind === "ams" ? "25571" : "25572") // names it apart from the ones above
        const [placed] = await Promise.all([written("POST", creation), submit.click()])
        pass(`${at}: the region is sent (${kind})`, placed.postDataJSON().region === id, placed.postData())
        const given = dialog.getByText(`${host}:24567`)
        await given.waitFor()
        pass(
          `${at}: the new tunnel's address is whole (${kind})`,
          await given.evaluate((e) => e.parentElement.scrollWidth <= e.parentElement.clientWidth),
        )
        await shot(`ports-live-${kind}`)
        await dialog.getByRole("button", { name: "Done" }).click()
        // A phone's list has no address column: there the tunnel's page, below, is where the address is shown.
        if (view === "desktop")
          await page
            .getByRole("button", { name: `Copy ${host}:24567` })
            .filter({ visible: true })
            .first()
            .waitFor()
        await shot(`list-${kind}`)
        await named(placed.postDataJSON().name).getByRole("link").first().click()
        await change.waitFor()
        pass(
          `${at}: its page has the address once and whole (${kind})`,
          times(await read(), `${host}:24567`) === 1 &&
            (await cut()) === "" &&
            (await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)),
          await read(),
        )
        await shot(`port-page-${kind}`)
      }
      await context.addCookies([{ name: "pb-dev-session", value: "rows", url: origin }])

      await page.goto(`${origin}/tunnels`)
      await named("quiet-lake-07").waitFor()
      pass(
        `${at}: temporary and lasting tunnels are in one list`,
        (await named("webhooks").count()) === 1 && !/\bpreviews?\b/i.test(await page.locator("body").innerText()),
      ) // the console never says it
      // A phone's list has no status column.
      if (view === "desktop")
        pass(
          `${at}: one with no time limit ends when stopped, not at its renewed lease`,
          /until stopped/.test(await named("quiet-lake-07").innerText()),
        )

      // A web app on a machine somebody shares with you gets a temporary tunnel.
      await page.route(/\/v1\/machines(\?|$)/, async (route) => {
        const answer = await route.fetch()
        const list = await answer.json()
        await route.fulfill({
          response: answer,
          json: {
            ...list,
            data: {
              ...list.data,
              items: list.data.items.map((each) =>
                each.id === "machine_8fe5aebf-a265-406e-99a5-5d6aed3ef272" ? { ...each, owner_account: "acc_1" } : each,
              ),
            },
          },
        })
      })
      await page.reload()
      await start()
      await dialog.getByRole("button", { name: /^Forwards to/ }).click()
      await page.getByRole("option", { name: /container-20261226t005315z/ }).click()
      await port.fill("3000")
      await dialog.getByRole("button", { name: "Create tunnel" }).click()
      await dialog.getByText(/is live$/).waitFor()
      pass(`${at}: a new one says who can open it`, /can open it/.test(await dialog.innerText()))
      await dialog.getByRole("button", { name: "Done" }).click()
      await page.unroute(/\/v1\/machines(\?|$)/)

      // The one just made, from its row: refused under a name in use and at the plan's limit, then made permanent.
      const row = page.getByRole("row", { name: /fresh-breeze/ }).first()
      // Read from the row also where its address column is hidden; the page below must show the same.
      const host = (
        await row.getByRole("button", { name: /^Copy /, includeHidden: true }).getAttribute("aria-label")
      ).replace(/^Copy /, "")
      await row.getByRole("button", { name: /^Actions for/ }).click()
      await page.getByRole("menuitem", { name: "Make permanent" }).click()
      const keep = dialog.locator("#permanent-name")
      pass(
        `${at}: the name starts as the address's first label`,
        (await keep.inputValue()) === host.split(".")[0],
        await keep.inputValue(),
      )
      await shot("permanent")
      const make = dialog.getByRole("button", { name: "Make permanent" })
      await keep.fill("grafana")
      await make.click()
      await dialog.getByText("already exists").waitFor()
      await keep.fill("over-limit")
      pass(`${at}: another name takes the refusal back`, (await dialog.getByText("already exists").count()) === 0)
      await make.click()
      await dialog.getByRole("button", { name: "Upgrade" }).waitFor()
      pass(`${at}: the plan's limit is said in the dialog`, /limit of 5 active tunnels/.test(await dialog.innerText()))
      const kept = `kept-${at}`
      await keep.fill(kept)
      const [made] = await Promise.all([written("POST", /\/tunnels\/[^/]+\/make-permanent$/), make.click()])
      const headers = made.headers()
      pass(
        `${at}: it is asked for by name, once, for the one as read`,
        made.postDataJSON().name === kept && Boolean(headers["idempotency-key"]) && headers["if-match"] === '"1"',
      )
      await named(kept).getByRole("link").first().click()
      await page.waitForURL(/\/tunnels\/tunnel_new/)
      await page.getByRole("heading", { name: kept }).waitFor()
      const facts = await page.locator("main dl dt").filter({ visible: true }).allInnerTexts()
      pass(
        `${at}: the tunnel opens with the same address`,
        (await page.locator("[data-link-header]").filter({ visible: true }).innerText())
          .replace(/\s+/g, "")
          .includes(host),
      )
      await page.goto(`${origin}/tunnels/tunnel_file`)
      await page.getByRole("button", { name: "Stop", exact: true }).waitFor()
      pass(
        `${at}: a shared file is not offered it`,
        (await page.getByRole("button", { name: "Make permanent" }).count()) === 0,
      )
      const temporaryFacts = await page.locator("main dl dt").filter({ visible: true }).allInnerTexts()
      pass(
        `${at}: both pages list the same facts`,
        facts.join() === temporaryFacts.join() && facts.join() === "Forwards to,Created,Ends,ID",
        `${facts} / ${temporaryFacts}`,
      )

      // One list of both, narrowed by the picked machine; the filter comes off in place.
      await page.goto(`${origin}/tunnels?machine=m2`)
      await named("quiet-lake-07").waitFor()
      pass(
        `${at}: the picked machine is kept`,
        new URL(page.url()).searchParams.get("machine") === "m2" &&
          (await named("webhooks").count()) === 1 &&
          (await named("home-assistant").count()) === 0,
      )
      if (view === "desktop") {
        const active = page.locator("[data-slot=sidebar] a[data-active]")
        pass(`${at}: the sidebar has one entry`, (await active.innerText()) === "Tunnels", await active.innerText())
      }
      await page.goto(`${origin}/machines/m1/tunnels`)
      await named("home-assistant").waitFor()
      const machine = page.getByRole("navigation", { name: "Machine", exact: true }).filter({ visible: true })
      pass(
        `${at}: a machine has one tab, for the temporary ones too`,
        (await machine.locator("[aria-current=page]").innerText()) === "Tunnels" &&
          (await named("brave-otter-41").count()) === 1,
      )

      // Live opens first; Paused and Ended are tabs with their counts, and there is no Status filter.
      await page.goto(`${origin}/tunnels`)
      await named("webhooks").waitFor()
      const tunnelTabs = page.getByRole("tablist", { name: "Tunnels" })
      const liveTab = tunnelTabs.getByRole("tab", { name: /^Live \d+$/ })
      const pausedTab = tunnelTabs.getByRole("tab", { name: /^Paused \d+$/ })
      const endedTab = tunnelTabs.getByRole("tab", { name: /^Ended \d+$/ })
      await liveTab.waitFor()
      await pausedTab.waitFor()
      await endedTab.waitFor()
      pass(
        `${at}: Live opens first with all three tabs and no Status filter`,
        (await liveTab.getAttribute("aria-selected")) === "true" &&
          (await page.getByRole("button", { name: "Filter" }).count()) === 0,
      )
      const liveStates = await rows.evaluateAll((all) =>
        all.map(
          (row) => row.querySelector('[aria-label="Paused"], [aria-label="Ended"]')?.getAttribute("aria-label") ?? "",
        ),
      )
      pass(
        `${at}: Live lists neither paused nor ended tunnels`,
        liveStates.length > 0 && liveStates.every((state) => state === ""),
      )
      await pausedTab.click()
      await page.waitForURL(`${origin}/tunnels?state=paused`)
      await rows.locator('[aria-label="Paused"]').first().waitFor()
      pass(
        `${at}: Paused lists only what is paused`,
        await rows.evaluateAll((all) => all.every((row) => row.querySelector('[aria-label="Paused"]') !== null)),
      )
      await endedTab.click()
      await page.waitForURL(`${origin}/tunnels?state=ended`)
      await rows.locator('[aria-label="Ended"]').first().waitFor()
      pass(
        `${at}: Ended lists only what ended`,
        await rows.evaluateAll((all) => all.every((row) => row.querySelector('[aria-label="Ended"]') !== null)),
      )
      pass(
        `${at}: Ended has no Who can open it column or badge`,
        (await page.getByRole("columnheader", { name: "Who can open it" }).count()) === 0 &&
          (await rows.evaluateAll((all) =>
            all.every((row) => !/Only me|People I choose|My team|Anyone with the/.test(row.innerText)),
          )),
      )
      if (view === "desktop")
        pass(
          `${at}: Ended shows each former address as plain text`,
          await rows.evaluateAll((all) =>
            all.every((row) => {
              const cell = row.querySelectorAll("td")[1]
              return Boolean(cell?.textContent?.trim()) && !cell.querySelector("a, button")
            }),
          ),
        )
      await shot("tunnels-ended")
      await liveTab.click()
      await page.waitForURL(`${origin}/tunnels`)
      await named("quiet-lake-07").waitFor()
      pass(`${at}: Live tab returns to live tunnels`, (await liveTab.getAttribute("aria-selected")) === "true")

      const grafana = named("grafana")
      if (view === "desktop") {
        await grafana.getByRole("button", { name: "Copy grafana.tunnel.example.test" }).click()
        pass(
          `${at}: an address copies itself`,
          (await page.evaluate(() => navigator.clipboard.readText())) === "grafana.tunnel.example.test",
        )
      }
      await grafana.getByRole("link").click()
      await page.waitForURL(`${origin}/tunnels/tunnel_t1`)
      pass(`${at}: a row opens its page`, true)

      // On Free there is one "Only me", with nothing to explain, and choosing people makes the link private.
      const access = page.getByRole("button", { name: /^Who can open it/ })
      const saved = () => written("PATCH", /\/tunnels\/tunnel_p1$/)
      await page.goto(`${origin}/tunnels/tunnel_p1`)
      await access.click()
      await page.getByRole("menuitemradio").first().waitFor()
      const offered = (await page.getByRole("menuitemradio").allInnerTexts()).map((text) => text.split("\n")[0])
      pass(
        `${at}: Free offers Only me and People I choose`,
        offered.join() === "Only me,People I choose" &&
          (await page.getByRole("menuitem", { name: /Anyone with the link/ }).count()) === 1,
        offered.join(),
      )
      await shot("access-menu-free")
      const list = page.locator("[data-viewer-access]")
      pass(`${at}: with Only me there is no list of people`, (await list.count()) === 0)
      const [closed] = await Promise.all([
        saved(),
        page.getByRole("menuitemradio", { name: /People I choose/ }).click(),
      ])
      pass(`${at}: a temporary one is made private in place`, closed.postDataJSON().access_mode === "private")
      await page.getByRole("button", { name: "Who can open it: People I choose" }).waitFor()
      await list.waitFor()
      pass(`${at}: People I choose opens the one list`, (await list.count()) === 1)
      await shot("access-private")
      await list.getByRole("textbox").fill("ana@example.test")
      const [listSaved] = await Promise.all([
        written("PUT", /\/browser-access\/policies\/tunnel\/tunnel_p1$/),
        list.getByRole("textbox").press("Enter"),
      ])
      pass(
        `${at}: the list is saved for the tunnel`,
        listSaved.postDataJSON().allowed_emails.join() === "ana@example.test",
      )
      await list.getByRole("button", { name: "Remove ana@example.test" }).waitFor()
      await access.click()
      await page.getByRole("menuitemradio", { name: /^Only me/ }).click()
      const [ended] = await Promise.all([
        saved(),
        page.getByRole("alertdialog").getByRole("button", { name: "Only me" }).click(),
      ])
      pass(`${at}: Only me ends the list in one change`, ended.postDataJSON().access_mode === "private")
      await list.waitFor({ state: "detached" })
      await page.getByRole("button", { name: "Who can open it: Only me" }).waitFor()

      await context.addCookies([{ name: "pb-dev-session", value: "pro", url: origin }])
      await page.goto(`${origin}/tunnels/tunnel_p1`)
      await access.click()
      await page.getByRole("menuitemradio", { name: /^Anyone/ }).click()
      const confirm = page.getByRole("alertdialog")
      await confirm.waitFor()
      const [opened] = await Promise.all([saved(), confirm.getByRole("button").last().click()])
      pass(`${at}: opening it up asks first`, opened.postDataJSON().access_mode === "public")
      // Gone from the page as soon as it is asked for: the change is made all the same.
      await page.goto(`${origin}/tunnels`)
      await page.goto(`${origin}/tunnels/tunnel_p1`)
      const anyone = page.getByRole("button", { name: "Who can open it: Anyone with the link" })
      await anyone.waitFor()
      pass(`${at}: leaving at once does not lose the change`, true)

      // A refused change is never shown as made, and says so on the page the person is on by then.
      await page.route("**/api/v1/tunnels/tunnel_p1", async (route) => {
        if (route.request().method() !== "PATCH") return route.fallback()
        await new Promise((done) => setTimeout(done, 1500))
        await route.fulfill({ status: 503, json: { error: { code: "unavailable", message: "Not now." } } })
      })
      await access.click()
      await Promise.all([saved(), page.getByRole("menuitemradio", { name: /People I choose/ }).click()])
      await page.getByText("Saving…").filter({ visible: true }).waitFor()
      pass(`${at}: until it is saved, who can open it reads as before`, (await anyone.count()) === 1)
      await page.getByRole("link", { name: "Tunnels", exact: true }).filter({ visible: true }).first().click()
      await page.waitForURL(`${origin}/tunnels`)
      await page.getByText("Couldn’t change who can open it").waitFor()
      pass(`${at}: a refused change is said on the next page`, true)
      await page.unroute("**/api/v1/tunnels/tunnel_p1")
    } catch (error) {
      pass(`${at}: ran to the end`, false, String(error).split("\n")[0])
      await shot("stopped")
    }
    await context.close()
  }
await browser.close()
process.exit(failed ? 1 : 0)
