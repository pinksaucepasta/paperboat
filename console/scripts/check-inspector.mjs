// Browser check: the Requests page of a temporary tunnel and of a lasting one, against scripts/pages-stub.mjs and a machine faked in the
// terminal worker's place (nothing is encrypted or sent anywhere): list, search, filters, the picked request, bodies by
// type, copy as curl, signatures, edit and replay in place, compare, HAR export, the keyboard, big and strange bodies, a tunnel's other address, capture off, and the phone layout.
//   ORIGIN=http://127.0.0.1:3171 PW_MODULE=... PW_CHROMIUM=... node scripts/check-inspector.mjs [shots dir]
import { mkdirSync, readFileSync } from "node:fs"
import { stubInspector, stubWebhookSecret } from "./machine-stub.mjs"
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
  await stubInspector(context, { asked, owner: () => owner, strange: true })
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
      (await rows.count()) === 28 && /billing/.test(await rows.first().textContent()),
    )
    pass(`${at}: a running request is shown`, await page.locator("[data-open-request]").isVisible())
    const ends = await rows.locator("td:nth-child(2)").evaluateAll((cells) =>
      cells.map((cell) => {
        const end = cell.querySelector("button > span > span:last-child")
        return end.getBoundingClientRect().right <= cell.getBoundingClientRect().right ? end.textContent : ""
      }),
    )
    pass(
      `${at}: every path shows its end`,
      ends.every(Boolean) && ends.includes("ards/117") && ends.includes("ards/116"),
    )
    pass(
      `${at}: the list has durations ${phone ? "only on a wide page" : ""}`.trim(),
      (await rows.first().locator("td").nth(2).isVisible()) === !phone,
    )
    await fits("the list")
    await shot("tunnel-list")

    const settled = (name, wait) =>
      wait.then(
        () => pass(`${at}: ${name}`, true),
        (error) => pass(`${at}: ${name}`, false, error.message.split("\n")[0]),
      )
    const tab = (name) => detail.getByRole("tab", { name, exact: true }).click()
    const more = async (name) => {
      await detail.getByRole("button", { name: "More for this request" }).click()
      await page.getByRole("menuitem", { name, exact: true }).click()
    }
    const exported = async (open) => {
      const [download] = await Promise.all([page.waitForEvent("download"), open()])
      return JSON.parse(readFileSync(await download.path(), "utf8")).log.entries
    }

    await row("500").click()
    await detail.waitFor()
    await settled("the answer comes first, as a tree", detail.getByRole("treeitem").first().waitFor())
    pass(`${at}: the title line`, /500\s+POST\s+\/hooks\/billing/.test(await detail.locator("h2").innerText()))
    pass(
      `${at}: duration and first byte`,
      /512 ms\s*first byte 40\d ms/.test(await detail.locator("[data-capture-facts]").innerText()),
    )
    await fits("a request")
    await shot("1-response")
    await detail.getByRole("button", { name: "Raw" }).click()
    pass(
      `${at}: Raw is the body as captured`,
      /^\{"error":"no such customer"/.test(await detail.locator("pre").innerText()),
    )
    await detail.getByRole("button", { name: "Raw" }).click()

    await tab("Request")
    const root = detail.locator("[aria-label=Fold]").first()
    await root.focus()
    await page.keyboard.press("ArrowLeft")
    pass(`${at}: the tree folds from the keyboard`, (await detail.getByText("invoice.paid").count()) === 0)
    await page.keyboard.press("ArrowRight")
    await detail.getByText("invoice.paid").waitFor()
    await detail.getByRole("button", { name: /^Headers/ }).click()
    await detail.getByRole("button", { name: /^Address/ }).click()
    const text = await detail.innerText()
    pass(
      `${at}: headers in full, public address, visitor`,
      text.includes("v1=") &&
        text.includes("https://grafana.tunnel.example.test/hooks/billing") &&
        text.includes("203.0.113.24"),
    )
    const signature = detail.getByRole("button", { name: /^Signature/ })
    pass(`${at}: a signature is not checked without a secret`, /Stripe, not checked/.test(await signature.innerText()))
    await signature.click()
    await detail.getByLabel("Stripe signing secret").fill("whsec_other")
    await settled("a wrong secret is not valid", detail.getByText("Stripe, not valid").waitFor())
    await detail.getByLabel("Stripe signing secret").fill(stubWebhookSecret)
    await settled("the right secret is valid", signature.getByText("valid", { exact: true }).waitFor())
    await fits("the request tab")
    await shot("request")
    const kept = await page.evaluate(() =>
      JSON.stringify([{ ...localStorage }, { ...sessionStorage }, location.href, document.cookie]),
    )
    pass(`${at}: the secret is kept nowhere`, !kept.includes(stubWebhookSecret))
    await more("Copy as curl for bash or zsh")
    await page.getByText("Copied as curl").first().waitFor()
    const curl = await page.evaluate(() => navigator.clipboard.readText())
    pass(
      `${at}: copied as curl`,
      /^curl -g \\\n {2}-X 'POST'/.test(curl) && curl.includes("--data-raw") && !/X-Forwarded/i.test(curl),
      curl.slice(0, 60).replace(/\s+/g, " "),
    )

    await detail.getByRole("button", { name: "Edit", exact: true }).click()
    const body = detail.getByRole("textbox", { name: "Body" })
    await body.waitFor()
    pass(`${at}: nothing is marked before a change`, (await detail.locator(".cm-changed-line").count()) === 0)
    await detail.locator("#replay-path").fill("/outside")
    await detail.getByRole("button", { name: "Send" }).click()
    await settled(
      "a refused path is explained, and the edit stays",
      detail.getByText("belongs to another route").waitFor(),
    )
    await detail.locator("#replay-path").fill("/hooks/billing?retry=1")
    pass(
      `${at}: the refusal goes with the next change`,
      (await detail.getByText("belongs to another route").count()) === 0,
    )
    await body.getByText("cus_81").dblclick()
    await page.keyboard.insertText("cus_82")
    await detail.locator(".cm-changed-line").waitFor()
    pass(`${at}: the changed line and address are marked`, /Was POST \/hooks\/billing/.test(await detail.innerText()))
    pass(`${at}: the signature will not match`, /signature won’t match this edit/.test(await detail.innerText()))
    await detail.getByRole("checkbox", { name: "Sign it again" }).click()
    await settled(
      "it is signed again with the secret typed before",
      detail.getByText("gets a new Stripe signature").waitFor(),
    )
    await fits("the edit")
    await shot("2-edit")
    if (!phone) {
      await row("/logo.png").click()
      await row("500").click()
      pass(
        `${at}: another row keeps the edit`,
        (await detail.locator("#replay-path").inputValue()) === "/hooks/billing?retry=1",
      )
    }
    await detail.getByRole("button", { name: "Send" }).click()
    await settled("after the replay Compare is open", detail.locator("[data-inspector-diff]").first().waitFor())
    await settled("Compare shows both answers", detail.getByText("no such customer").first().waitFor())
    pass(
      `${at}: the replay is picked`,
      /200\s+POST\s+\/hooks\/billing\?retry=1/.test(await detail.locator("h2").innerText()),
    )
    await fits("compare")
    await shot("3-compare")
    await detail.getByRole("button", { name: "Request", exact: true }).click()
    await settled("Compare shows the changed request", detail.getByText("cus_82").first().waitFor())
    await tab("Request")
    await detail
      .getByRole("button", { name: /^Signature/ })
      .click()
      .catch(() => {})
    await settled("the new signature is valid", detail.getByText("Stripe, valid").waitFor())
    const one = await exported(() => more("Export as HAR"))
    pass(
      `${at}: one request as HAR, without its signature`,
      one.length === 1 && one[0].request.postData.text.includes("cus_82") && !JSON.stringify(one).includes("v1="),
    )
    await back()
    const order = await rows.evaluateAll((all) =>
      all.map((each) => [...each.cells].map((cell) => cell.textContent).join(" ")),
    )
    const failedAt = order.findIndex((each) => / 500$/.test(each.trim()))
    pass(
      `${at}: the replay stands directly above its original`,
      /Replay/.test(order[failedAt - 1]),
      order.slice(0, 3).join(" | "),
    )
    if (!phone) {
      await rows.nth(0).click()
      await rows.nth(0).getByRole("button").focus()
      await page.keyboard.press("End")
      pass(
        `${at}: arrow keys and End move through the list`,
        /dashboards\/100/.test(await detail.locator("h2").innerText()),
      )
    }

    await row("/login").click()
    await tab("Request")
    pass(
      `${at}: a form body is a table`,
      (await detail.locator('section[aria-label="Request body"] td').allInnerTexts()).join() === "user,ada,next,/home",
    )
    await back()
    await row("/logo.png").click()
    await tab("Response")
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
    await search.pressSequentially("sta")
    await page.keyboard.press("ArrowDown")
    await page.keyboard.press("Enter")
    await page.getByRole("option", { name: /^status:5xx/ }).click()
    await page.waitForFunction(() => document.querySelectorAll("[data-capture-id]").length === 2)
    pass(`${at}: a filter is completed`, (await search.inputValue()) === "status:5xx ")
    await shot("filter-text")
    await search.fill("method:post status:2xx")
    await page.waitForFunction(() => document.querySelectorAll("[data-capture-id]").length === 2)
    await page.keyboard.press("Escape")
    await page.keyboard.press("Escape")
    pass(`${at}: Escape keeps the filter`, (await search.inputValue()) === "method:post status:2xx")
    const listed = await exported(async () => {
      await page.getByRole("button", { name: "More for all requests" }).click()
      await page.getByRole("menuitem", { name: "Export as HAR", exact: true }).click()
    })
    pass(`${at}: the filtered list as HAR`, listed.length === 2 && !JSON.stringify(listed).includes("stub-token"))
    await search.fill("")
    await page.keyboard.press("Escape")
    await page.getByRole("button", { name: "Filter" }).click()
    await page.getByRole("menuitem", { name: "Duration" }).click()
    await page.getByRole("menuitemradio", { name: "Over 500 ms" }).click()
    await page.waitForFunction(() => document.querySelectorAll("[data-capture-id]").length === 3)
    pass(`${at}: the duration filter`, /500[^]*reports[^]*events/.test((await rows.allTextContents()).join()))
    await page.getByRole("button", { name: "Remove Duration filter" }).click()
    await page.getByRole("button", { name: "Filter" }).click()
    await page.getByRole("menuitem", { name: "Response size" }).click()
    await page.getByRole("menuitemradio", { name: "Over 100 KB" }).click()
    await page.waitForFunction(() => document.querySelectorAll("[data-capture-id]").length === 1)
    pass(`${at}: the size filter`, /assets/.test(await rows.first().textContent()))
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
        (await rows.count()) === 32,
    )
    await shot("temporary-list")
    // Bodies made to hold the page up: the page still answers within a second.
    for (const [path, name] of [
      ["/strange/long-line", "one line of 64 KB"],
      ["/strange/deep", "JSON 30000 levels deep"],
      ["/strange/wide", "JSON with 30000 values"],
      ["/strange/html", "HTML from a stranger"],
    ]) {
      await search.fill(`path:${path}`)
      await page.waitForFunction(() => document.querySelectorAll("[data-capture-id]").length === 1)
      await page.keyboard.press("Escape")
      const before = Date.now()
      await row(path).click()
      await detail.locator("h2", { hasText: path }).waitFor()
      await page.evaluate(() => new Promise((done) => requestAnimationFrame(() => setTimeout(done))))
      pass(`${at}: ${name} doesn’t freeze the page`, Date.now() - before < 3_000, `${Date.now() - before} ms`)
      if (path.endsWith("html")) {
        await detail.getByText("<script>").first().waitFor()
        pass(
          `${at}: HTML stays text`,
          (await detail.locator("iframe, script, img, a[href]").count()) === 0 &&
            !(await page.evaluate(() => window.ran)),
        )
      }
      await back()
    }
    await search.fill("")
    await page.keyboard.press("Escape")
    await page.getByRole("button", { name: "More for all requests" }).click()
    await shot("menu")
    await page.getByRole("menuitem", { name: "Clear" }).click()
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
