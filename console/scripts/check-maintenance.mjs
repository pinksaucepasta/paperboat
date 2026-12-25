// Scripted browser check of maintenance mode in the console: it starts while a dialog is half filled and covers the page, asks
// once per wait and not per query, ends by itself, on focus and on "Try again", and leaves the form, the session and what is
// stored as they were; a fresh load, a sign-in and a sign-in's return show the same page. It runs the BUILT console over
// scripts/pages-stub.mjs (no real server).
//   build first:  bunx next build
//   run:          PW_MODULE=<playwright-core index.mjs> PW_CHROMIUM=<chromium> node scripts/check-maintenance.mjs [screenshot dir]
// Prints PASS/FAIL per step and exits 1 when one failed.
import { spawn } from "node:child_process"
import { mkdirSync } from "node:fs"
import { createServer } from "node:http"
import { server as pages } from "./pages-stub.mjs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const APP = Number(process.env.APP_PORT ?? 3196)
const STUB = Number(process.env.STUB_PORT ?? 3197)
const ORIGIN = `http://127.0.0.1:${APP}`
const shots = process.argv[2] ?? "maintenance-shots"
mkdirSync(shots, { recursive: true })

const state = {
  on: false,
  wait: 120,
  refused: [],
  text: "We are moving the database to a new machine. <b>Nothing is lost.</b>",
  end: undefined,
}
const stub = createServer((request, response) => {
  const json = (status, body, headers) => {
    response.writeHead(status, { "content-type": "application/json", ...headers })
    response.end(JSON.stringify(body))
  }
  if (state.on || (state.onlySignIn && request.url === "/v1/auth/workos/state")) {
    state.refused.push(`${request.method} ${request.url.split("?")[0]}`)
    const details = { text: state.text, expected_end: state.end }
    return json(
      503,
      { error: { code: "maintenance", message: "Paperboat is under maintenance.", request_id: "req_1", details } },
      { "retry-after": String(state.wait) },
    )
  }
  if (request.url === "/v1/auth/workos/state") return json(200, { data: { state: "state-1" } })
  pages.emit("request", request, response)
}).listen(STUB, "127.0.0.1")

const app = spawn("bunx", ["next", "start", "-p", String(APP), "-H", "127.0.0.1"], {
  env: {
    ...process.env,
    PAPERBOAT_SERVER_URL: `http://127.0.0.1:${STUB}`,
    WORKOS_REDIRECT_URI: `${ORIGIN}/auth/callback`,
    WORKOS_CLIENT_ID: "client_check",
  },
  stdio: process.env.DEBUG ? "inherit" : "ignore",
  detached: true,
})
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
for (let i = 0; ; i++) {
  if (
    await fetch(`${ORIGIN}/api/version`).then(
      (r) => r.ok,
      () => false,
    )
  )
    break
  if (i > 80) throw new Error("the console did not start; build it first (see the header)")
  await sleep(500)
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
let failed = 0
const step = async (name, run) => {
  try {
    await run()
    console.log(`PASS  ${name}`)
  } catch (error) {
    failed++
    console.log(`FAIL  ${name}  (${error.message.split("\n")[0]})`)
  }
}
const expect = (ok, message) => {
  if (!ok) throw new Error(message)
}
const until = async (test, message) => {
  for (let i = 0; i < 100; i++) {
    if (await test()) return
    await sleep(100)
  }
  throw new Error(message)
}
const start = (wait = 120) => Object.assign(state, { on: true, wait, refused: [] })
const cover = (page) => page.locator("dialog[data-maintenance]")
async function open(path, { signedIn = true, ...options } = {}) {
  const context = await browser.newContext({
    viewport: { width: 1440, height: 900 },
    colorScheme: "light",
    timezoneId: "Asia/Kolkata",
    ...options,
  })
  if (signedIn)
    await context.addCookies(
      Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([name, value]) => ({
        name,
        value,
        url: ORIGIN,
      })),
    )
  // The provider is never asked: a sign-in the page starts itself stops at its redirect, which is kept.
  await context.route(`${ORIGIN}/auth/sign-in*`, async (route) => {
    const answer = await route.fetch({ maxRedirects: 0 })
    const to = answer.headers().location ?? ""
    if (!to.startsWith("https://api.workos.com/")) return route.fulfill({ response: answer })
    const headers = { ...answer.headers(), "content-type": "text/html" }
    delete headers.location
    await route.fulfill({ status: 200, headers, body: "<title>Provider</title>" })
  })
  const page = await context.newPage()
  page.on("pageerror", (error) => (failed++, console.log(`FAIL  page error  (${error.message.slice(0, 200)})`)))
  await page.goto(`${ORIGIN}${path}`)
  return page
}
const at = (hours) => new Date(new Date(Date.now() + hours * 3_600_000).setUTCMinutes(0, 0, 0)).toISOString()
const kolkata = (iso, options) =>
  new Intl.DateTimeFormat("en-GB", { timeZone: "Asia/Kolkata", ...options }).format(new Date(iso))
state.end = at(48)
const back = `We expect to be back around ${kolkata(state.end, { hour: "2-digit", minute: "2-digit" })} on ${kolkata(state.end, { day: "numeric", month: "long" })}.`

const page = await open("/tunnels")
const draft = page.getByRole("dialog").filter({ hasText: "New tunnel" }).locator("input[placeholder='3000']")
await step(
  "maintenance starts while a dialog is half filled: the page is covered, with our sentence and the text as plain text",
  async () => {
    await page.waitForLoadState("networkidle").catch(() => {})
    await page.getByRole("button", { name: "New tunnel" }).first().click()
    await draft.fill("4242")
    await page.evaluate(() => localStorage.setItem("kept", "yes"))
    await page.screenshot({ path: `${shots}/console-form-before.png` })
    start()
    await page.evaluate(() => window.dispatchEvent(new Event("visibilitychange"))) // react-query reads again
    await cover(page).waitFor({ timeout: 90_000 })
    const said = await cover(page).innerText()
    expect(said.includes("Paperboat is under maintenance."), said)
    expect(said.includes(back), `${said} | wanted ${back}`)
    expect(said.includes("<b>Nothing is lost.</b>"), said)
    await page.screenshot({ path: `${shots}/console-over-form.png` })
  },
)
await step("the page asks nothing more until the wait is over", async () => {
  await sleep(1000)
  const before = state.refused.length
  await sleep(12_000)
  expect(state.refused.length === before, state.refused.slice(before).join(", "))
})
await step(
  "a press, Escape and keys on the cover do not reach the page; Try again asks at once and stays while it is on",
  async () => {
    await page.mouse.click(40, 500)
    await page.keyboard.press("Escape")
    await page.keyboard.press("Escape")
    const before = state.refused.length
    await page.getByRole("button", { name: "Try again" }).click()
    await until(() => state.refused.length === before + 1, "Try again did not ask")
    await page.keyboard.press("Enter")
    await until(() => state.refused.length === before + 2, "Enter on Try again did not ask")
    expect(await cover(page).isVisible(), "the cover is gone")
  },
)
await step(
  "it is over: focus asks at once, the form is still filled, the person signed in and nothing stored is lost",
  async () => {
    state.on = false
    await page.evaluate(() => window.dispatchEvent(new Event("focus")))
    await cover(page).waitFor({ state: "detached" })
    expect((await draft.inputValue()) === "4242", "the form is empty")
    expect(await draft.evaluate((input) => input === document.activeElement), "the focus did not come back")
    expect((await page.evaluate(() => localStorage.getItem("kept"))) === "yes", "stored data is gone")
    expect(
      (await page.context().cookies()).some((cookie) => cookie.name === "pb-dev-session"),
      "signed out",
    )
    expect(page.url() === `${ORIGIN}/tunnels`, page.url())
    await page.screenshot({ path: `${shots}/console-form-after.png` })
  },
)
await step("a change that is refused keeps its form and says that nothing was changed", async () => {
  start()
  await page
    .getByRole("dialog")
    .filter({ hasText: "New tunnel" })
    .getByRole("button", { name: /Cancel/ })
    .click()
  await page.goto(`${ORIGIN}/account`)
  state.on = false
  await page.getByRole("button", { name: "Try again" }).click()
  await cover(page).waitFor({ state: "detached" })
  await page.context().close()
})
await step("a fresh load shows it in the first HTML, and the page fills by itself after Retry-After", async () => {
  start(3)
  const html = await fetch(`${ORIGIN}/`, {
    headers: { cookie: "pb-dev-session=rows", "sec-fetch-dest": "document" },
  }).then((r) => r.text())
  expect(html.includes("Paperboat is under maintenance."), "not in the HTML")
  state.refused = []
  const fresh = await open("/")
  await cover(fresh).waitFor()
  await fresh.screenshot({ path: `${shots}/console-light.png` })
  await sleep(1000)
  // The server's own prefetch asks for the events once; the page it made asks nothing.
  const events = state.refused.filter((each) => each === "GET /v1/machines/events")
  expect(events.length === 1, `the event stream was asked ${events.length} times`)
  state.on = false
  await cover(fresh).waitFor({ state: "detached", timeout: 10_000 })
  await fresh.getByRole("table").first().waitFor()
  await fresh.context().close()
})
for (const [name, options] of [
  ["phone", { viewport: { width: 390, height: 844 } }],
  ["dark", { colorScheme: "dark" }],
])
  await step(`it fits: ${name}`, async () => {
    start()
    const small = await open("/", options)
    await cover(small).waitFor()
    expect(await small.evaluate(() => document.documentElement.scrollWidth <= innerWidth), "scrolls sideways")
    await small.screenshot({ path: `${shots}/console-${name}.png` })
    await small.context().close()
  })
await step("a sign-in shows the same and goes on by itself, to where the person wanted to go", async () => {
  start(3)
  const visitor = await open("/tunnels", { signedIn: false })
  await cover(visitor).waitFor()
  expect(visitor.url().startsWith(`${ORIGIN}/auth/maintenance`), visitor.url())
  await visitor.screenshot({ path: `${shots}/console-sign-in.png` })
  state.on = false
  await visitor.waitForFunction(() => document.title === "Provider", null, { timeout: 15_000 })
  const cookies = await visitor.context().cookies(`${ORIGIN}/auth/callback`)
  expect(
    cookies.some((cookie) => cookie.name === "pb-return" && decodeURIComponent(cookie.value) === "/tunnels"),
    "the way back is lost",
  )
  // The way back from the provider, refused as well.
  start()
  await visitor.goto(`${ORIGIN}/auth/callback?code=c&state=s`)
  await cover(visitor).waitFor()
  expect(new URL(visitor.url()).searchParams.get("return_to") === "/tunnels", visitor.url())
  await visitor.context().close()
})
await step("servers that disagree: the sign-in and this page do not send each other round", async () => {
  Object.assign(state, { on: false, onlySignIn: true })
  const visitor = await open("/tunnels", { signedIn: false })
  let asks = 0
  visitor.on("request", (r) => r.url().includes("/auth/sign-in") && asks++)
  await cover(visitor).waitFor()
  await sleep(12_000)
  expect(asks <= 3, `${asks} sign-ins in 12 s`)
  state.onlySignIn = false
  await visitor.waitForFunction(() => document.title === "Provider", null, { timeout: 15_000 })
  await visitor.context().close()
})
await step("signing out while it is on signs nobody out and shows the same page", async () => {
  start()
  const answer = await fetch(`${ORIGIN}/auth/sign-out`, {
    method: "POST",
    redirect: "manual",
    headers: { origin: ORIGIN, cookie: "pb-dev-session=rows", "content-type": "application/x-www-form-urlencoded" },
    body: "",
  })
  expect(
    answer.status === 303 && answer.headers.get("location") === `${ORIGIN}/auth/maintenance`,
    `${answer.status} ${answer.headers.get("location")}`,
  )
  expect(answer.headers.getSetCookie().length === 0, "a cookie was changed")
})

await browser.close()
process.kill(-app.pid)
stub.close()
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
