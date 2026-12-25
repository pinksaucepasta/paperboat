// Browser check: the Requests page of a temporary tunnel and of a lasting one, against scripts/pages-stub.mjs and a machine faked in the
// terminal worker's place (nothing is encrypted or sent anywhere): list, search, filters, the picked request, bodies by
// type, copy as curl, replay, edit and replay, a tunnel's other address, capture off, and the phone layout.
//   ORIGIN=http://127.0.0.1:3171 PW_MODULE=... PW_CHROMIUM=... node scripts/check-inspector.mjs [shots dir]
import { mkdirSync } from "node:fs"
import { stubInspector } from "./machine-stub.mjs"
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
const check = async ({ name: view, ...device }, colorScheme) => {
  const at = `${view}-${colorScheme}`
  const phone = view === "phone"
  const context = await browser.newContext({
    ...device,
    colorScheme,
    reducedMotion: "reduce",
    permissions: ["clipboard-read", "clipboard-write"],
  })
  await context.addCookies([
    { name: "pb-dev-session", value: "rows", url: origin },
    { name: "pb-workspace", value: "personal", url: origin },
  ])
  let owner = "m1"
  const asked = []
  await stubInspector(context, { asked, owner: () => owner })
  const page = await context.newPage()
  page.setDefaultTimeout(20_000)
  const problems = []
  page.on("pageerror", (error) => problems.push(error.message))
  page.on(
    "console",
    (message) =>
      message.type() === "error" && !/Failed to load resource/.test(message.text()) && problems.push(message.text()),
  )
  const shot = (name) => shots && page.screenshot({ path: `${shots}/${name}-${at}.png` })
  const rows = page.locator("[data-capture-id]")
  const detail = page.locator("[data-capture-detail]:visible")
  const row = (text) => rows.filter({ hasText: text }).first()
  const back = async () => phone && (await detail.getByRole("button", { name: "Requests" }).click())
  const fits = async (name) => {
    const wide = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
    pass(`${at}: ${name} has no sideways scroll`, wide <= 0, wide > 0 ? `${wide} px` : "")
  }
  try {
    await page.goto(`${origin}/tunnels/tunnel_t1`, { timeout: 60_000 })
    const link = page.locator('a[href$="/inspect"]')
    await link.waitFor()
    await shot("tunnel-link")
    await fits("the tunnel page")
    await link.click()
    await rows.first().waitFor({ timeout: 60_000 })
    pass(
      `${at}: the tunnel's route is asked for`,
      asked[0]?.resource_kind === "tunnel" && asked[0]?.resource_id === "tunnel_t1" && asked[0]?.route_id === "r1",
      JSON.stringify(asked[0]),
    )
    pass(
      `${at}: every request is listed, newest first`,
      (await rows.count()) === 28 && /billing/.test(await rows.first().innerText()),
    )
    pass(`${at}: a running request is shown`, await page.locator("[data-open-request]").isVisible())
    await fits("the list")
    await shot("tunnel-list")

    await row("500").click()
    await detail.waitFor()
    const text = await detail.innerText()
    pass(
      `${at}: headers in full, public address, visitor`,
      text.includes("v1=5f2b") &&
        text.includes("https://grafana.tunnel.example.test/hooks/billing") &&
        text.includes("203.0.113.24"),
    )
    pass(
      `${at}: JSON is laid out`,
      (await detail.locator("pre").first().innerText()).includes('\n  "type": "invoice.paid"'),
    )
    await fits("a request")
    await shot("tunnel-request")
    await detail.getByRole("button", { name: "Copy as curl" }).click()
    await page.getByRole("menuitem", { name: "For bash or zsh" }).click()
    await page.getByText("Copied as curl").first().waitFor()
    const curl = await page.evaluate(() => navigator.clipboard.readText())
    pass(
      `${at}: copied as curl`,
      /^curl -g \\\n {2}-X 'POST'/.test(curl) && curl.includes("--data-raw") && !/X-Forwarded/i.test(curl),
      curl.slice(0, 60).replace(/\s+/g, " "),
    )

    await detail.getByRole("button", { name: "Edit and replay" }).click()
    const dialog = page.getByRole("dialog")
    await dialog.locator("#replay-path").fill("/outside")
    await dialog.getByRole("button", { name: "Replay", exact: true }).click()
    pass(
      `${at}: a refused path is explained`,
      await dialog
        .getByText("belongs to another route")
        .waitFor()
        .then(
          () => true,
          () => false,
        ),
    )
    await dialog.locator("#replay-path").fill("/hooks/billing?retry=1")
    await dialog.locator("#replay-body").fill('{"id":"evt_edited"}')
    await shot("edit-replay")
    await dialog.getByRole("button", { name: "Replay", exact: true }).click()
    await dialog.waitFor({ state: "hidden" })
    await page.waitForFunction(() =>
      /retry=1/.test([...document.querySelectorAll("[data-capture-detail]")].map((each) => each.innerText).join()),
    )
    pass(`${at}: the edited replay opens`, /evt_edited/.test(await detail.innerText()))
    await back()
    pass(`${at}: the replay is marked in the list`, /Replay/.test(await rows.first().innerText()))

    await row("/login").click()
    pass(
      `${at}: a form body is a table`,
      (await detail.locator("section", { hasText: "Request body" }).locator("td").allInnerTexts()).join() ===
        "user,ada,next,/home",
    )
    await back()
    await row("/logo.png").click()
    pass(`${at}: an image is shown`, await detail.locator("img").isVisible())
    await back()
    await row("/api/health").click()
    pass(`${at}: no answer has its cause`, /Nothing answers on the service/.test(await detail.innerText()))
    await shot("service-down")
    await back()

    const search = page.getByPlaceholder("Search path, headers, body")
    await search.fill("no such customer")
    await page.waitForFunction(() => document.querySelectorAll("[data-capture-id]").length === 1)
    pass(`${at}: search reads bodies`, /500/.test(await rows.first().innerText()))
    await search.fill("")
    await page.getByRole("button", { name: "Filter" }).click()
    await page.getByRole("menuitem", { name: "Duration" }).click()
    await page.getByRole("menuitemradio", { name: "Over 500 ms" }).click()
    await page.waitForFunction(() => document.querySelectorAll("[data-capture-id]").length === 3)
    pass(`${at}: the duration filter`, /500[^]*reports[^]*events/.test((await rows.allInnerTexts()).join()))
    await page.getByRole("button", { name: "Remove Duration filter" }).click()
    await page.getByRole("button", { name: "Filter" }).click()
    await page.getByRole("menuitem", { name: "Response size" }).click()
    await page.getByRole("menuitemradio", { name: "Over 100 KB" }).click()
    await page.waitForFunction(() => document.querySelectorAll("[data-capture-id]").length === 1)
    pass(`${at}: the size filter`, /assets/.test(await rows.first().innerText()))
    await shot("filtered")
    await page.getByRole("button", { name: "Remove Response size filter" }).click()
    if (!phone)
      pass(
        `${at}: a long duration stays on one line`,
        /15m 0s/.test(await row("/events").innerText()) && (await row("/events").boundingBox()).height <= 34,
      )
    await row("/events").click()
    pass(
      `${at}: a stream that went on says so`,
      /still running/.test(await detail.innerText()) && !/keeps at most/.test(await detail.innerText()),
    )
    await shot("stream-cut")
    await back()

    await page.locator('[data-filter="route"]').click()
    await page.getByRole("menuitemradio", { name: /status\.example\.test/ }).click()
    await page.locator('[data-inspector-state="Capture is off"]').waitFor()
    pass(`${at}: the other address has its own requests`, asked.at(-1).route_id === "r2")
    await shot("capture-off")
    await page.getByRole("button", { name: "Turn on capture" }).click()
    pass(
      `${at}: capture turns on`,
      await page
        .locator('[data-inspector-state="No requests yet"]')
        .waitFor()
        .then(
          () => true,
          () => false,
        ),
    )
    await shot("no-requests")

    await page.goto(`${origin}/tunnels/tunnel_p1/inspect`, { timeout: 60_000 })
    await rows.first().waitFor()
    pass(
      `${at}: a temporary tunnel uses the same page`,
      asked.at(-1).resource_kind === "tunnel" &&
        asked.at(-1).resource_id === "tunnel_p1" &&
        (await rows.count()) === 28,
    )
    await shot("temporary-list")
    await page.getByRole("button", { name: "Clear" }).click()
    await page.getByRole("alertdialog").getByRole("button", { name: "Clear" }).click()
    pass(
      `${at}: Clear empties the list and capture stays on`,
      await page
        .locator('[data-inspector-state="No requests yet"]')
        .waitFor()
        .then(
          () => true,
          () => false,
        ),
    )
    pass(`${at}: no page errors`, problems.length === 0, problems.join("; "))
  } catch (error) {
    pass(`${at}: ran to the end`, false, error.message.split("\n").slice(0, 3).join(" "))
    await shot("failed")
  }
  await context.close()
}
for (const colorScheme of ["light", "dark"]) await Promise.all(views.map((view) => check(view, colorScheme)))
await browser.close()
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
