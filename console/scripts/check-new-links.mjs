// Browser check: a tunnel is created completely from the console (with a time limit and an address on your domain too), a new
// preview says who can open it, a running preview's access changes in place, a preview is made permanent, and Tunnels |
// Previews are tabs that keep the picked machine. Runs against scripts/pages-stub.mjs (it creates and changes things):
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
    const page = await context.newPage()
    page.setDefaultTimeout(20_000)
    const shot = (name) => shots && page.screenshot({ path: `${shots}/${name}-${at}.png` })
    const dialog = page.getByRole("dialog")
    const written = (method, path) =>
      page.waitForRequest((request) => request.method() === method && path.test(new URL(request.url()).pathname))
    try {
      await page.goto(`${origin}/tunnels`)
      await page.getByRole("button", { name: "New tunnel" }).first().click()
      const submit = dialog.getByRole("button", { name: "Create tunnel" })
      pass(`${at}: Create tunnel waits for a name`, await submit.isDisabled())
      const names = async () => (await dialog.locator("label, dt, [data-slot=field-label]").allInnerTexts()).map((text) => text.trim())
      const shared = ["Machine", "Port", "Who can open it", "How long", "Address"]
      const asked = [...new Set(await names())]
      pass(`${at}: a tunnel asks what a preview does, then its own`, asked.join() === [...shared, "Name", "What to share"].join(), asked.join())
      await dialog.locator("#tunnel-name").fill("My App!")
      await dialog.locator("#tunnel-port").fill("8080")
      await dialog.getByRole("button", { name: /^Who can open it/ }).click()
      await page.getByRole("menuitemradio").first().waitFor()
      await shot("tunnel-new-access")
      await page.keyboard.press("Escape")
      await shot("tunnel-new")
      const name = `my-app-${at}`
      await dialog.locator("#tunnel-name").fill(name)
      const [request] = await Promise.all([written("POST", /\/machines\/[^/]+\/tunnels$/), submit.click()])
      const sent = request.postDataJSON()
      pass(
        `${at}: the machine is asked for the tunnel`,
        sent.name === name && !("expires_at" in sent) && sent.access_mode === "public" && sent.workspace === "personal" && sent.origin.address === "localhost:8080",
        JSON.stringify(sent),
      )
      await dialog.getByText(`${name} is live`).waitFor()
      const live = await dialog.innerText()
      pass(`${at}: the address and who can open it are shown`, live.includes(`${name}.tunnel.example.test`) && /can open it/.test(live), live.replace(/\s+/g, " "))
      await shot("tunnel-live")
      await dialog.getByRole("button", { name: "Done" }).click()
      pass(`${at}: the list has it`, (await page.getByRole("link", { name }).count()) > 0)

      await page.getByRole("button", { name: "New tunnel" }).first().click()
      await dialog.locator("#tunnel-name").fill(name)
      await submit.click()
      await dialog.getByText("already exists").waitFor()
      pass(`${at}: a refusal is said in the form`, await submit.isEnabled())
      await shot("tunnel-refused")
      await page.keyboard.press("Escape")

      for (const [label, ok] of [["docs", true], ["taken", false]]) {
        const own = `${label}-${at}`
        await page.getByRole("button", { name: "New tunnel" }).first().click()
        await dialog.locator("#tunnel-name").fill(own)
        await dialog.getByRole("button", { name: "Until you delete it" }).click()
        await page.getByRole("menuitemradio", { name: "8 hours" }).click()
        await dialog.getByRole("button", { name: "Generated" }).click()
        await page.getByRole("menuitemradio", { name: "On your domain" }).click()
        pass(`${at}: Create tunnel waits for the address on your domain (${label})`, await submit.isDisabled())
        // The address field comes before the tunnel's own name once your domains are loaded.
        const named = dialog.getByRole("textbox", { name: "Name", exact: true })
        await named.nth(1).waitFor()
        await named.first().fill(label)
        if (ok) await shot("tunnel-new-own")
        const [limited, bound] = await Promise.all([written("POST", /\/machines\/[^/]+\/tunnels$/), written("POST", /\/tunnels\/[^/]+\/domains$/), submit.click()])
        const hours = (Date.parse(limited.postDataJSON().expires_at) - Date.now()) / 3_600_000
        pass(`${at}: the time limit is sent (${label})`, hours > 7.9 && hours <= 8, String(hours))
        pass(`${at}: the domain is added to its route (${label})`, bound.postDataJSON().hostname === `${label}.example.test` && Boolean(bound.postDataJSON().route_id), bound.postData())
        await dialog.getByText(`${own} is live`).waitFor()
        const said = (await dialog.innerText()).replace(/\s+/g, " ")
        pass(
          `${at}: ${ok ? "the second address is named" : "the tunnel is there, and why its domain is not"}`,
          ok ? said.includes("Also at docs.example.test") : /is created, but taken\.example\.test wasn’t added to it\. taken\.example\.test is used by another tunnel/.test(said),
          said,
        )
        await shot(ok ? "tunnel-own-live" : "tunnel-own-refused")
        await dialog.getByRole("button", { name: "Done" }).click()
      }

      await page.getByRole("button", { name: "New tunnel" }).first().click()
      const game = `game-${at}`
      await dialog.getByRole("button", { name: "UDP service" }).click()
      await dialog.locator("#tunnel-name").fill(game)
      await dialog.locator("#tunnel-port").fill("53")
      await submit.click()
      await dialog.getByText("often abused to flood other people").waitFor()
      const anyway = dialog.getByRole("button", { name: "Share anyway" })
      pass(`${at}: an often abused UDP service asks first`, (await anyway.isEnabled()) && (await dialog.getByText("Reference:").count()) === 0)
      await shot("tunnel-udp-confirm")
      await dialog.locator("#tunnel-port").fill("19132")
      pass(`${at}: another port takes the question back`, await submit.isEnabled())
      await dialog.locator("#tunnel-port").fill("53")
      const [confirmed] = await Promise.all([written("POST", /\/machines\/[^/]+\/tunnels$/), anyway.click()])
      const sentUdp = confirmed.postDataJSON()
      pass(`${at}: the yes is sent`, sentUdp.origin.scheme === "udp" && sentUdp.origin.acknowledge_abuse_risk === true && sentUdp.access_mode === "public", JSON.stringify(sentUdp))
      const address = dialog.getByText(`${game}.tunnel.example.test:24567`)
      await address.waitFor()
      pass(`${at}: the whole address is readable`, await address.evaluate((e) => e.parentElement.scrollWidth <= e.parentElement.clientWidth))
      pass(`${at}: a UDP tunnel shows its port and has nothing to open`, (await dialog.getByRole("button", { name: "Open" }).count()) === 0)
      await shot("tunnel-udp-live")
      await dialog.getByRole("button", { name: "Done" }).click()

      await page.goto(`${origin}/previews`)
      await page.getByText("quiet-lake-07").first().waitFor()
      pass(`${at}: a preview with no time limit ends when stopped, not at its renewed lease`, (await page.getByText("When stopped").count()) > 0)
      await page.getByRole("button", { name: "New preview" }).first().click()
      await dialog.locator("#preview-port").waitFor()
      const settings = [...new Set(await names())]
      pass(`${at}: a preview asks for the shared settings in the same order`, settings.join() === shared.join(), settings.join())
      await shot("preview-new")
      await dialog.getByRole("button", { name: "Create preview" }).click()
      await dialog.getByText("Preview is live").waitFor()
      pass(`${at}: a new preview says who can open it`, /can open it/.test(await dialog.innerText()))
      await shot("preview-live")

      await dialog.getByRole("button", { name: "Done" }).click()

      // The preview just made, from its row: refused under a name in use and at the plan's limit, then made permanent.
      const row = page.getByRole("row", { name: /fresh-breeze/ }).first()
      const host = (await row.getByRole("link").first().innerText()).trim()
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
      pass(`${at}: the plan's limit is said in the dialog`, /limit of 5 active previews and tunnels/.test(await dialog.innerText()))
      const kept = `kept-${at}`
      await keep.fill(kept)
      const [made] = await Promise.all([written("POST", /\/previews\/[^/]+\/make-permanent$/), make.click()])
      const headers = made.headers()
      pass(`${at}: it is asked for by name, once, for the preview as read`, made.postDataJSON().name === kept && Boolean(headers["idempotency-key"]) && headers["if-match"] === '"1"')
      await page.waitForURL(/\/tunnels\/tunnel_kept/)
      await page.getByRole("heading", { name: kept }).waitFor()
      const facts = await page.locator("main dl dt").filter({ visible: true }).allInnerTexts()
      pass(`${at}: the tunnel opens with the preview's address`, (await page.locator("[data-link-header]").filter({ visible: true }).innerText()).replace(/\s+/g, "").includes(host))
      const old = new URL(made.url()).pathname.split("/").at(-2)
      await page.goto(`${origin}/previews/${old}`)
      await page.waitForURL(/\/tunnels\/tunnel_kept/)
      pass(`${at}: the old preview page leads to the tunnel`, true)

      await page.goto(`${origin}/previews/preview_file`)
      await page.getByRole("button", { name: "Stop", exact: true }).waitFor()
      pass(`${at}: a shared file is not offered it`, (await page.getByRole("button", { name: "Make permanent" }).count()) === 0)
      const previewFacts = await page.locator("main dl dt").filter({ visible: true }).allInnerTexts()
      pass(`${at}: both pages list the same facts`, facts.join() === previewFacts.join() && facts.join() === "Forwards to,Created,Ends,ID", `${facts} / ${previewFacts}`)

      // Tunnels | Previews: tabs of one page, with the picked machine kept, on the machine's page as well.
      const tabs = page.getByRole("navigation", { name: "Tunnels and previews" }).filter({ visible: true })
      await page.goto(`${origin}/previews?machine=m2`)
      await page.getByText("quiet-lake-07").first().waitFor()
      await tabs.getByRole("link", { name: "Tunnels" }).click()
      await page.waitForURL(`${origin}/tunnels?machine=m2`)
      await page.getByRole("link", { name: "webhooks" }).first().waitFor()
      pass(`${at}: the picked machine is kept`, (await page.getByRole("link", { name: "home-assistant" }).filter({ visible: true }).count()) === 0)
      if (view === "desktop") {
        const active = page.locator("[data-slot=sidebar] a[data-active]")
        await tabs.getByRole("link", { name: "Previews" }).click()
        await page.waitForURL(`${origin}/previews?machine=m2`)
        pass(`${at}: the sidebar stays on Tunnels and has no Previews`, (await active.innerText()) === "Tunnels" && (await page.locator("[data-slot=sidebar] a", { hasText: "Previews" }).count()) === 0, await active.innerText())
      }
      await page.goto(`${origin}/machines/m1/tunnels`)
      await tabs.getByRole("link", { name: "Previews" }).click()
      await page.waitForURL(`${origin}/machines/m1/previews`)
      const machine = page.getByRole("navigation", { name: "Machine", exact: true }).filter({ visible: true })
      pass(`${at}: a machine has one tab for both`, (await machine.locator("[aria-current=page]").innerText()) === "Tunnels" && (await machine.getByRole("link", { name: "Previews" }).count()) === 0)

      // Ended previews are a filter; × goes back to the live ones.
      await page.goto(`${origin}/previews`)
      const counts = page.locator("[data-preview-counts]")
      await counts.waitFor()
      const [countsBox, filterBox] = [await counts.boundingBox(), await page.getByRole("button", { name: "Filter" }).boundingBox()]
      pass(`${at}: the live and ended counts are in the toolbar's row`, /^\d+ live · \d+ ended$/.test(await counts.innerText()) && countsBox.y > filterBox.y && countsBox.y < filterBox.y + filterBox.height, await counts.innerText())
      await page.getByRole("button", { name: "Filter" }).click()
      await page.getByRole("menuitemradio", { name: /^Ended \d/ }).click()
      await page.locator("[data-filter=state][data-filter-value=ended]").waitFor()
      await page.getByRole("columnheader", { name: "Preview" }).waitFor()
      await shot("previews-ended")
      await page.getByRole("button", { name: "Remove Status filter" }).click()
      await page.getByText("quiet-lake-07").first().waitFor()
      pass(`${at}: Ended is a filter that comes off`, (await page.locator("[data-filter=state]").count()) === 0)

      await page.goto(`${origin}/previews/preview_p1`)
      const access = page.getByRole("button", { name: /^Who can open it/ })
      await access.click()
      await page.getByRole("menuitemradio", { name: /Only people you choose/ }).waitFor()
      await shot("preview-access-menu")
      const [closed] = await Promise.all([
        written("PATCH", /\/previews\/preview_p1$/),
        page.getByRole("menuitemradio", { name: /Only people you choose/ }).click(),
      ])
      pass(`${at}: a preview is made private in place`, closed.postDataJSON().access_mode === "private")
      await page.getByRole("button", { name: "Who can open it: Only people you choose" }).waitFor()
      await shot("preview-private")
      await access.click()
      await page.getByRole("menuitemradio").first().click()
      const confirm = page.getByRole("alertdialog")
      await confirm.waitFor()
      await shot("preview-open-up")
      const [opened] = await Promise.all([written("PATCH", /\/previews\/preview_p1$/), confirm.getByRole("button").last().click()])
      pass(`${at}: opening it up asks first`, opened.postDataJSON().access_mode === "public")
      await confirm.waitFor({ state: "hidden" })
      await page.getByRole("button", { name: /^Who can open it: You, plus/ }).waitFor()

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
