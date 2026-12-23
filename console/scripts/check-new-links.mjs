// Browser check: tunnels are created completely from the console (web, at a chosen name, on your domain, ending by themselves,
// TCP and UDP; what the Free plan has no room for is offered privately), a temporary one's access changes in place and it is
// made permanent, and Tunnels lists all: filters, counts, copying an address, opening a row, the picked machine. Runs against scripts/pages-stub.mjs (it creates and changes things):
//   ORIGIN=http://127.0.0.1:3171 PW_MODULE=... PW_CHROMIUM=... node scripts/check-new-links.mjs [shots dir]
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
    const context = await browser.newContext({ ...device, colorScheme, reducedMotion: "reduce" })
    await context.addCookies([
      { name: "pb-dev-session", value: "rows", url: origin },
      { name: "pb-workspace", value: "personal", url: origin },
    ])
    await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin })
    const page = await context.newPage()
    page.setDefaultTimeout(20_000)
    const shot = (name) => shots && page.screenshot({ path: `${shots}/${name}-${at}.png` })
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
      pass(`${at}: what it asks, in order`, asked.join() === "Machine,Port,Who can open it,Address,Keep it running", asked.join())
      await shot("tunnel-new")
      await submit.click()
      pass(`${at}: Create says a port is missing and goes there`, (await dialog.getByText("Enter a port").count()) === 1 && (await port.evaluate((e) => e === document.activeElement)))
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
        sent.name === name && sent.subdomain === name && !("expires_at" in sent) && sent.access_mode === "public" && sent.workspace === "personal" && sent.origin.address === "localhost:8080",
        JSON.stringify(sent),
      )
      await dialog.getByText(`${name} is live`).waitFor()
      const live = await dialog.innerText()
      pass(`${at}: the address and who can open it are shown`, live.includes(`${name}.tunnel.example.test`) && /can open it/.test(live), live.replace(/\s+/g, " "))
      await shot("tunnel-live")
      await dialog.getByRole("button", { name: "Done" }).click()
      pass(`${at}: the list has it`, (await page.getByRole("link", { name }).count()) > 0)

      for (const [label, ok] of [["docs", true], ["taken", false]]) {
        await start()
        await port.fill("8080")
        await pick(/^Keep it running/, "8 hours")
        await pick(/^Domain/, "example.test")
        await address.fill(label)
        if (ok) await shot("tunnel-new-own")
        const [limited, bound] = await Promise.all([written("POST", creation), written("POST", /\/tunnels\/[^/]+\/domains$/), submit.click()])
        const hours = (Date.parse(limited.postDataJSON().expires_at) - Date.now()) / 3_600_000
        pass(`${at}: the time limit is sent (${label})`, hours > 7.9 && hours <= 8, String(hours))
        pass(`${at}: the domain is added to its route (${label})`, bound.postDataJSON().hostname === `${label}.example.test` && Boolean(bound.postDataJSON().route_id), bound.postData())
        await dialog.getByText(/is live$/).waitFor()
        const said = (await dialog.innerText()).replace(/\s+/g, " ")
        pass(
          `${at}: ${ok ? "the second address is named" : "the tunnel is there, and why its domain is not"}`,
          ok ? said.includes("Also at docs.example.test") : /is created, but taken\.example\.test wasn’t added to it\. taken\.example\.test is used by another tunnel/.test(said),
          said,
        )
        await shot(ok ? "tunnel-own-live" : "tunnel-own-refused")
        await dialog.getByRole("button", { name: "Done" }).click()
      }

      // The Free plan has no public TCP or UDP: private use is one press away, at the machine's own address.
      await start()
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      await port.fill("25565")
      await dialog.getByText("Needs Pro or your own edge").waitFor()
      pass(`${at}: Free offers Upgrade and an edge of your own`, (await dialog.getByRole("button", { name: "Upgrade" }).count()) === 1 && (await dialog.getByRole("button", { name: "Add an edge" }).count()) === 1 && (await submit.count()) === 0)
      await shot("ports-free")
      await dialog.getByRole("button", { name: "Use privately" }).click()
      await dialog.getByRole("button", { name: "Copy 127.100.1.1:25565" }).click()
      pass(`${at}: privately it has an address to copy at once`, (await page.evaluate(() => navigator.clipboard.readText())) === "127.100.1.1:25565")
      await shot("ports-privately")
      await dialog.getByRole("button", { name: "Done" }).click()

      await context.addCookies([{ name: "pb-dev-session", value: "pro", url: origin }])
      await page.goto(`${origin}/tunnels`)
      await start()
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      pass(`${at}: both protocols are chosen to begin with`, (await dialog.getByRole("button", { name: "Protocol: Both" }).count()) === 1)
      await port.fill("5432")
      pass(`${at}: a database's port is TCP alone, with a warning`, (await dialog.getByRole("button", { name: "Protocol: TCP" }).count()) === 1 && (await dialog.getByText("PostgreSQL on 5432 will be open to everyone.").count()) === 1)
      await pick(/^Who can open it/, /^Only me/)
      pass(`${at}: private TCP names the command that opens it`, (await dialog.getByText("pb access tunnel homelab-5432").count()) === 1)
      await pick(/^Who can open it/, /^Anyone/)
      await pick(/^Protocol/, "UDP")
      await port.fill("53")
      await submit.click()
      await dialog.getByText("often abused to flood other people").waitFor()
      const anyway = dialog.getByRole("button", { name: "Share anyway" })
      pass(`${at}: an often abused UDP service asks first`, (await anyway.isEnabled()) && (await dialog.getByText("Reference:").count()) === 0)
      await shot("tunnel-udp-confirm")
      await port.fill("19132")
      pass(`${at}: another port takes the question back`, await submit.isEnabled())
      await port.fill("53")
      const [confirmed] = await Promise.all([written("POST", creation), anyway.click()])
      const sentUdp = confirmed.postDataJSON()
      pass(`${at}: the yes is sent`, sentUdp.origin.scheme === "udp" && sentUdp.origin.acknowledge_abuse_risk === true && sentUdp.access_mode === "public", JSON.stringify(sentUdp))
      await dialog.getByRole("button", { name: "Done" }).click()

      // Both on one tunnel, at a name on your domain: one request, one public port, and the DNS record it needs.
      const game = `game-${at}`
      await start()
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      await port.fill("25565")
      await pick(/^Domain/, "example.test")
      await address.fill(game)
      await shot("ports-own")
      const [both] = await Promise.all([written("POST", creation), submit.click()])
      const sentBoth = both.postDataJSON()
      pass(`${at}: TCP and UDP are one request`, sentBoth.origin.scheme === "tcp" && sentBoth.udp_origin?.address === sentBoth.origin.address, JSON.stringify(sentBoth))
      const whole = dialog.getByText(`${game}.example.test:24567`)
      await whole.waitFor()
      pass(`${at}: the whole address is readable`, await whole.evaluate((e) => e.parentElement.scrollWidth <= e.parentElement.clientWidth))
      await dialog.getByText("Add this CNAME record").waitFor()
      pass(`${at}: it has the DNS record to add and nothing to open`, (await dialog.getByRole("button", { name: "Open" }).count()) === 0)
      await shot("ports-live")
      await dialog.getByRole("button", { name: "Done" }).click()
      const rows = page.locator("main tbody tr").filter({ visible: true })
      const named = (name) => rows.filter({ has: page.getByRole("link", { name, exact: true }) })
      pass(`${at}: the list has them as one tunnel`, (await rows.filter({ hasText: "TCP + UDP" }).filter({ hasText: game }).count()) === 1)

      // On your own edges in several regions, a TCP or UDP tunnel also says where it enters; a web one never does.
      await context.addCookies([{ name: "pb-dev-session", value: "own", url: origin }])
      await page.goto(`${origin}/tunnels`)
      await start()
      await port.fill("25565")
      const region = dialog.getByRole("button", { name: /^Region/ })
      const tall = (await dialog.boundingBox()).height
      pass(`${at}: a web tunnel has no region to choose`, (await region.count()) === 0)
      await dialog.getByRole("button", { name: "TCP / UDP" }).click()
      await dialog.getByRole("button", { name: "Region: Amsterdam" }).waitFor()
      pass(`${at}: the region changes no size`, Math.abs((await dialog.boundingBox()).height - tall) < 1)
      await region.click()
      pass(`${at}: an offline region cannot be chosen`, (await page.getByRole("menuitemradio", { name: /New York.*Offline/s }).getAttribute("aria-disabled")) === "true")
      await shot("ports-region")
      await page.getByRole("menuitemradio", { name: /Delhi/ }).click()
      await address.fill(`region-${at}`)
      const [placed] = await Promise.all([written("POST", creation), submit.click()])
      pass(`${at}: the region is sent`, placed.postDataJSON().region === "reg_del", placed.postData())
      await dialog.getByRole("button", { name: "Done" }).click()
      await context.addCookies([{ name: "pb-dev-session", value: "rows", url: origin }])

      await page.goto(`${origin}/previews`)
      await page.waitForURL(`${origin}/tunnels`)
      await named("quiet-lake-07").waitFor()
      pass(`${at}: /previews opens the one list`, (await named("webhooks").count()) === 1 && !/\bpreviews?\b/i.test((await page.locator("body").innerText()).replaceAll(".preview.example", "")))
      pass(`${at}: one with no time limit ends when stopped, not at its renewed lease`, /until stopped/.test(await named("quiet-lake-07").innerText()))

      // A web app on a machine somebody shares with you is the server's temporary kind.
      await page.route(/\/v1\/machines(\?|$)/, async (route) => {
        const answer = await route.fetch()
        const list = await answer.json()
        await route.fulfill({ response: answer, json: { ...list, data: { ...list.data, items: list.data.items.map((each) => (each.id === "m3" ? { ...each, owner_account: "acc_1" } : each)) } } })
      })
      await page.reload()
      await start()
      await dialog.getByRole("button", { name: /^Machine/ }).click()
      await page.getByRole("option", { name: /build-runner/ }).click()
      await port.fill("3000")
      await dialog.getByRole("button", { name: "Create tunnel" }).click()
      await dialog.getByText(/is live$/).waitFor()
      pass(`${at}: a new one says who can open it`, /can open it/.test(await dialog.innerText()))
      await dialog.getByRole("button", { name: "Done" }).click()
      await page.unroute(/\/v1\/machines(\?|$)/)

      // The one just made, from its row: refused under a name in use and at the plan's limit, then made permanent.
      const row = page.getByRole("row", { name: /fresh-breeze/ }).first()
      const host = (await row.getByRole("button", { name: /^Copy / }).innerText()).trim()
      await row.getByRole("button", { name: /^Actions for/ }).click()
      await page.getByRole("menuitem", { name: "Make permanent…" }).click()
      const keep = dialog.locator("#permanent-name")
      pass(`${at}: the name starts as the address's first label`, (await keep.inputValue()) === host.split(".")[0], await keep.inputValue())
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
      const [made] = await Promise.all([written("POST", /\/previews\/[^/]+\/make-permanent$/), make.click()])
      const headers = made.headers()
      pass(`${at}: it is asked for by name, once, for the one as read`, made.postDataJSON().name === kept && Boolean(headers["idempotency-key"]) && headers["if-match"] === '"1"')
      await page.waitForURL(/\/tunnels\/tunnel_kept/)
      await page.getByRole("heading", { name: kept }).waitFor()
      const facts = await page.locator("main dl dt").filter({ visible: true }).allInnerTexts()
      pass(`${at}: the tunnel opens with the same address`, (await page.locator("[data-link-header]").filter({ visible: true }).innerText()).replace(/\s+/g, "").includes(host))
      const old = new URL(made.url()).pathname.split("/").at(-2)
      await page.goto(`${origin}/previews/${old}`)
      await page.waitForURL(/\/tunnels\/tunnel_kept/)
      pass(`${at}: the old preview page leads to the tunnel`, true)

      await page.goto(`${origin}/previews/preview_file`)
      await page.getByRole("button", { name: "Stop", exact: true }).waitFor()
      pass(`${at}: a shared file is not offered it`, (await page.getByRole("button", { name: "Make permanent" }).count()) === 0)
      const previewFacts = await page.locator("main dl dt").filter({ visible: true }).allInnerTexts()
      pass(`${at}: both pages list the same facts`, facts.join() === previewFacts.join() && facts.join() === "Forwards to,Created,Ends,ID", `${facts} / ${previewFacts}`)

      // One list of both, narrowed by the picked machine; the filter comes off in place.
      await page.goto(`${origin}/previews?machine=m2`)
      await named("quiet-lake-07").waitFor()
      pass(`${at}: the picked machine is kept`, new URL(page.url()).searchParams.get("machine") === "m2" && (await named("webhooks").count()) === 1 && (await named("home-assistant").count()) === 0)
      if (view === "desktop") {
        const active = page.locator("[data-slot=sidebar] a[data-active]")
        pass(`${at}: the sidebar has one entry`, (await active.innerText()) === "Tunnels" && (await page.locator("[data-slot=sidebar] a", { hasText: "Previews" }).count()) === 0, await active.innerText())
      }
      await page.goto(`${origin}/machines/m1/tunnels`)
      await named("home-assistant").waitFor()
      const machine = page.getByRole("navigation", { name: "Machine", exact: true }).filter({ visible: true })
      pass(`${at}: a machine has one tab, for the temporary ones too`, (await machine.locator("[aria-current=page]").innerText()) === "Tunnels" && (await machine.getByRole("link", { name: "Previews" }).count()) === 0 && (await named("brave-otter-41").count()) === 1)

      // What runs is first; ended ones are a filter, and × takes it off.
      await page.goto(`${origin}/tunnels`)
      await named("webhooks").waitFor()
      const texts = await rows.allInnerTexts()
      const paused = texts.findIndex((text) => /Paused/.test(text))
      pass(`${at}: paused tunnels come after all that runs, ended ones not at all`, paused > 0 && texts.slice(paused).every((text) => /Paused/.test(text)) && !texts.some((text) => /Ended/.test(text)))
      if (view === "desktop") {
        const counts = page.locator("[data-tunnel-counts]")
        const [countsBox, filterBox] = [await counts.boundingBox(), await page.getByRole("button", { name: "Filter" }).boundingBox()]
        pass(`${at}: the counts are in the toolbar's row`, /^\d+ live( · \d+ paused)? · \d+ ended$/.test(await counts.innerText()) && countsBox.y > filterBox.y && countsBox.y < filterBox.y + filterBox.height, await counts.innerText())
      }
      await page.getByRole("button", { name: "Filter" }).click()
      await page.getByRole("menuitemradio", { name: /^Ended \d/ }).click()
      await page.locator("[data-filter=state][data-filter-value=ended]").waitFor()
      await rows.filter({ hasText: "Ended" }).first().waitFor()
      pass(`${at}: Ended lists only what ended`, (await rows.allInnerTexts()).every((text) => /Ended/.test(text)))
      await shot("tunnels-ended")
      await page.getByRole("button", { name: "Remove Status filter" }).click()
      await named("quiet-lake-07").waitFor()
      pass(`${at}: Ended is a filter that comes off`, (await page.locator("[data-filter=state]").count()) === 0)

      const grafana = named("grafana")
      await grafana.getByRole("button", { name: "Copy grafana.tunnel.example.test" }).click()
      pass(`${at}: an address copies itself`, (await page.evaluate(() => navigator.clipboard.readText())) === "grafana.tunnel.example.test")
      await grafana.getByRole("link").click()
      await page.waitForURL(`${origin}/tunnels/tunnel_t1`)
      pass(`${at}: a row opens its page`, true)

      await page.goto(`${origin}/previews/preview_p1`)
      const access = page.getByRole("button", { name: /^Who can open it/ })
      await access.click()
      await page.getByRole("menuitemradio", { name: /People I choose/ }).waitFor()
      await shot("preview-access-menu")
      const [closed] = await Promise.all([
        written("PATCH", /\/previews\/preview_p1$/),
        page.getByRole("menuitemradio", { name: /People I choose/ }).click(),
      ])
      pass(`${at}: a temporary one is made private in place`, closed.postDataJSON().access_mode === "private")
      await page.getByRole("button", { name: "Who can open it: People I choose" }).waitFor()
      await shot("preview-private")
      await access.click()
      await page.getByRole("menuitemradio", { name: /webhooks open/ }).click()
      const confirm = page.getByRole("alertdialog")
      await confirm.waitFor()
      await shot("preview-open-up")
      const [opened] = await Promise.all([written("PATCH", /\/previews\/preview_p1$/), confirm.getByRole("button").last().click()])
      pass(`${at}: opening it up asks first`, opened.postDataJSON().access_mode === "public")
      await confirm.waitFor({ state: "hidden" })
      await page.getByRole("button", { name: /^Who can open it: Only me, webhooks open/ }).waitFor()

      await page.goto(`${origin}/tunnels/tunnel_t1`)
      await page.getByRole("button", { name: /^Who can open it/ }).click()
      await page.getByRole("menuitemradio").first().waitFor()
      await shot("tunnel-access-menu")
    } catch (error) {
      pass(`${at}: ran to the end`, false, String(error).split("\n")[0])
      await shot("stopped")
    }
    await context.close()
  }
await browser.close()
process.exit(failed ? 1 : 0)
