// Browser check: a tunnel is created completely from the console, a new preview says who can open it, and a running
// preview's access changes in place. Runs against scripts/pages-stub.mjs (it creates and changes things):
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
        sent.name === name && sent.access_mode === "public" && sent.workspace === "personal" && sent.origin.address === "localhost:8080",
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
      await shot("preview-new")
      await dialog.getByRole("button", { name: "Create preview" }).click()
      await dialog.getByText("Preview is live").waitFor()
      pass(`${at}: a new preview says who can open it`, /can open it/.test(await dialog.innerText()))
      await shot("preview-live")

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
