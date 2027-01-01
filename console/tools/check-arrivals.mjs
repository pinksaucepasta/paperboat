// A click before the page's code runs; a one-time link and the way back from a provider, completed; and an unsaved policy that outlives the reload a new release
// needs. Against tools/pages-stub.mjs, like check-selfhost-words.mjs:
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node tools/check-arrivals.mjs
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
    { name: "pb-stub", value: "selfhost", url: origin },
    { name: "pb-dev-session", value: "rows", url: origin },
    { name: "pb-workspace", value: "personal", url: origin },
  ])
  const page = await context.newPage()
  page.setDefaultTimeout(60_000)
  const sent = []
  page.on(
    "request",
    (request) =>
      request.method() === "POST" &&
      /\/auth\/.*(use|callback)$/.test(request.url()) &&
      sent.push([new URL(request.url()).pathname, request.postDataJSON()]),
  )
  try {
    await run(page, sent)
    console.log(`PASS  ${name}`)
  } catch (error) {
    failed++
    console.log(`FAIL  ${name}: ${error.message.split("\n")[0]} (at ${page.url()})`)
  }
  await context.close()
}
const same = (sent, wanted) => expect(JSON.stringify(sent) === JSON.stringify(wanted), `sent ${JSON.stringify(sent)}`)

await step(
  "before the page's code runs no button takes a click or the keyboard, and Search works right after",
  async (page) => {
    let run
    const held = new Promise((done) => (run = done))
    await page.route(/\/_next\/static\/.*\.js/, async (route) => {
      await held
      await route.continue().catch(() => {}) // asked for by a load before the last one
    })
    const search = page.getByRole("button", { name: "Search", exact: true }).filter({ visible: true }).first()
    // A page stays invisible until its code runs when its data took over 300 ms (prefetch.ts), as on a server just started.
    for (let loads = 1, shown = false; !shown; loads++) {
      await page.goto(`${origin}/network/domains`, { waitUntil: "commit" })
      shown = await search.waitFor({ timeout: 5_000 }).then(
        () => true,
        () => false,
      )
      expect(shown || loads < 10, "Domains never shows its buttons before its code runs")
    }
    expect(await page.locator("[data-waiting]").count(), "the page's code ran: nothing was tried early")
    const box = await search.boundingBox()
    const [x, y] = [box.x + box.width / 2, box.y + box.height / 2]
    const under = await page.evaluate(([x, y]) => Boolean(document.elementFromPoint(x, y)?.closest("button")), [x, y])
    expect(!under, "Search takes a click that nothing answers")
    await search.focus()
    expect(await page.evaluate(() => document.activeElement?.tagName !== "BUTTON"), "Search takes the keyboard")
    const links = new Set()
    for (let i = 0; i < 40; i++) {
      await page.keyboard.press("Tab")
      const on = await page.evaluate(() => [
        document.activeElement?.tagName,
        document.activeElement?.getAttribute("href"),
      ])
      expect(on[0] !== "BUTTON", "Tab stops at a button that does not work yet")
      if (on[1]) links.add(on[1])
    }
    expect(links.has("/terminals") && links.has("/tunnels"), `Tab reaches the links: ${[...links]}`)
    run()
    await page.locator("[data-waiting]").waitFor({ state: "detached" })
    await search.focus()
    await page.keyboard.press("Enter")
    await page.getByPlaceholder("Search or run a command").waitFor()
  },
)

await step(
  "a one-time link leaves the address bar, is used by its button only, and opens the console",
  async (page, sent) => {
    await page.goto(`${origin}/link#token=link-FIXTURE-token`)
    await page.getByRole("heading", { name: "Join Acme" }).waitFor()
    expect(!page.url().includes("token"), "the token stays in the address bar")
    same(sent, [])
    await page.getByLabel("Name").fill("Lisa")
    await page.getByLabel("Password").fill("a sufficiently long password")
    await page.getByRole("button", { name: "Join" }).click()
    await page.waitForURL(`${origin}/`)
    same(sent, [
      [
        "/api/v1/auth/links/use",
        { token: "link-FIXTURE-token", name: "Lisa", password: "a sufficiently long password" },
      ],
    ])
  },
)

await step(
  "the way back from a provider hands its code over once and goes where the sign-in was headed",
  async (page, sent) => {
    await page.goto(`${origin}/link`)
    await page.evaluate(() => sessionStorage.setItem("pb-after-sign-in", "/tunnels"))
    await page.goto(`${origin}/login/provider/company?code=code-FIXTURE&state=state-FIXTURE`)
    await page.waitForURL(`${origin}/tunnels`)
    same(sent, [["/api/v1/auth/providers/company/callback", { code: "code-FIXTURE", state: "state-FIXTURE" }]])
  },
)

await step("a diff whose file is gone reloads the page, keeps the unsaved policy, and then opens", async (page) => {
  await page.goto(`${origin}/access`)
  const file = page.locator("textarea").filter({ visible: true }).first()
  await file.waitFor()
  await page.waitForLoadState("networkidle").catch(() => {})
  await file.press("Control+End")
  await file.pressSequentially("// unsaved")
  await page.getByLabel("Unsaved changes").waitFor()
  await page.getByRole("tab", { name: "History" }).click()
  // After a deploy every file the page does not have yet is gone, until it is loaded again. A build's names say nothing.
  let gone = true
  await page.route("**/*", (route) => {
    if (route.request().isNavigationRequest()) gone = false
    return gone && route.request().url().includes("/_next/static/") ? route.fulfill({ status: 404 }) : route.continue()
  })
  const reloaded = page.waitForEvent("load")
  await page.getByRole("button", { name: "Diff" }).first().click()
  await reloaded
  await page.getByLabel("Unsaved changes").waitFor()
  await page.getByRole("button", { name: "Diff" }).first().click()
  await page.locator("[data-policy-diff]").waitFor()
  await page.getByRole("tab", { name: "Policy file" }).click()
  expect((await file.inputValue()).includes("// unsaved"), "the unsaved text is gone")
})

await step(
  "a script of the page that does not arrive is said, with Try again, and never leaves it empty",
  async (page) => {
    const html = await (await page.goto(`${origin}/account/delete`)).text()
    const scripts = [
      ...new Set([...html.matchAll(/<script[^>]* src="([^"]*\/_next\/static\/[^"]+)"/g)].map(([, src]) => src)),
    ]
    expect(scripts.length > 3, `only ${scripts.length} scripts in the page`)
    const shown = (tab, text) => tab.getByText(text, { exact: true }).filter({ visible: true }).first()
    const empty = []
    let said = 0
    const left = [...scripts]
    await Promise.all(
      Array.from({ length: 4 }, async () => {
        for (let src; (src = left.pop());) {
          const tab = await page.context().newPage()
          const file = (url) => url.href.startsWith(new URL(src, origin).href)
          await tab.route(file, (route) => route.abort())
          await tab.goto(`${origin}/account/delete`)
          const error = shown(tab, "This page couldn’t load")
          // Some are only fetched ahead: without them the page is still whole.
          await error
            .or(shown(tab, "What is deleted"))
            .first()
            .waitFor({ timeout: 10_000 })
            .catch(() => empty.push(src))
          if (await error.isVisible()) {
            said++
            await tab.unroute(file)
            await shown(tab, "Try again").or(shown(tab, "Retry")).first().click()
            await shown(tab, "What is deleted").waitFor({ timeout: 15_000 })
          }
          await tab.close()
        }
      }),
    )
    console.log(
      `      ${scripts.length} scripts, each missing once: ${said} times the error, ${empty.length} times an empty page`,
    )
    expect(said > 0 && empty.length === 0, `the page stays empty without ${empty.join(", ")}`)
  },
)

await browser.close()
process.exit(failed === 0 ? 0 : 1)
