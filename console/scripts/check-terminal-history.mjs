// The output from before a terminal was attached, and searching it, against scripts/pages-stub.mjs (its header says how
// to start the stub and the console). The stub's worker plays a machine with 20,000 lines: the screen comes first, the
// history follows in pages, typing is not held up, someone scrolled up is not moved, search finds an old line.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-terminal-history.mjs
import { mkdirSync } from "node:fs"
import { machineTicket } from "./machine-stub.mjs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.env.OUT
if (out) mkdirSync(out, { recursive: true })
let failed = 0

// The machine's side, in place of the page's encryption worker (which unpacks real chunks; these are plain).
function worker({ lines, pageMs }) {
  const told = new BroadcastChannel("stub")
  const encode = (text) => new TextEncoder().encode(text)
  const row = (n) =>
    `entry ${String(n).padStart(5, "0")} ${n === 7 ? "the needle is here" : "go test ok api/store 1.038s"}\r\n`
  const all = encode(Array.from({ length: lines }, (_, i) => row(i + 1)).join("") + "$ ")
  const visible = () => Array.from({ length: 23 }, (_, i) => row(lines - 22 + i)).join("") + "$ "
  const pieces = []
  for (let at = 0; at < all.length; at += 32 << 10) pieces.push([at, all.subarray(at, at + (32 << 10))])
  let callback
  let batch = 0
  let sequence = all.length
  let size = "24;80"
  const send = (event) =>
    self.postMessage({
      type: "events",
      callbackID: callback,
      batch: { id: ++batch, events: [{ connection_id: "one", ...event }] },
    })
  const output = (channel, data) => {
    const start_sequence = String(sequence)
    sequence += data.length
    send({ type: "output", channel, data, start_sequence, next_sequence: String(sequence) })
  }
  const methods = {
    ready: () => null,
    createIdentity: () => ({ id: "identity", public_key_sha256: "0".repeat(64) }),
    inspectRoot: () => ({ root_key_id: "key_stub", fingerprint: "0".repeat(64) }),
    connect: (_, callbackID) => {
      callback = callbackID
      // As a machine attaches: the screen and 200 lines above it.
      const screen = encode(Array.from({ length: 222 }, (_, i) => row(lines - 221 + i)).join("") + "$ ")
      setTimeout(
        () =>
          send({ type: "attached", role: "owner", columns: 80, rows: 24, screen, screen_sequence: String(all.length) }),
        20,
      )
      return { id: "one" }
    },
    resize: ([, columns, rows]) => {
      if (`${rows};${columns}` === size) return
      size = `${rows};${columns}`
      output(2, encode(`\x1b[8;${size}t`))
    },
    sendInput: ([, data]) => {
      told.postMessage({ kind: "input", at: Date.now() })
      output(1, data)
    },
    history: async ([, before]) => {
      told.postMessage({ kind: "history", before })
      await new Promise((resolve) => setTimeout(resolve, pageMs))
      const boundary = before === "0" ? all.length : Number(before)
      const chunks = pieces
        .filter(([at, data]) => at + data.length <= boundary)
        .slice(-4)
        .map(([at, data]) => ({
          start: String(at),
          end: String(at + data.length),
          columns: 80,
          rows: 24,
          modes: "",
          data: data.slice(),
        }))
      return {
        result: {
          boundary: before === "0" ? String(all.length) : "0",
          screen: before === "0" ? encode(`\x1b[8;24;80t${visible()}`) : new Uint8Array(),
          chunks,
          next_before: chunks[0].start,
        },
      }
    },
  }
  self.onmessage = async ({ data }) => {
    if (data.type === "call")
      self.postMessage({
        type: "result",
        id: data.id,
        value: (await methods[data.method]?.(data.args, data.callbackID)) ?? {},
      })
  }
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })

async function open(options, stub = { lines: 20_000, pageMs: 150 }) {
  const context = await browser.newContext(options)
  context.setDefaultTimeout(20000)
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([name, value]) => ({
      name,
      value,
      url: origin,
    })),
  )
  await context.addInitScript(() => {
    window.stubLog = []
    new BroadcastChannel("stub").onmessage = ({ data }) => window.stubLog.push(data)
    window.longest = 0
    new PerformanceObserver((list) =>
      list.getEntries().forEach((entry) => (window.longest = Math.max(window.longest, entry.duration))),
    ).observe({
      entryTypes: ["longtask"],
    })
  })
  await context.route("**/terminal/browser-terminal-worker.js*", (route) =>
    route.fulfill({ contentType: "text/javascript", body: `(${worker})(${JSON.stringify(stub)})` }),
  )
  await context.route("**/api/v1/terminal-sessions/*/browser-ticket", async (route) => {
    const session = await context.request
      .get(route.request().url().replace("/browser-ticket", "/sharing"))
      .then((r) => r.json())
    await route.fulfill({ json: { data: { ...machineTicket(session.data.target.machine_id), role: "owner" } } })
  })
  const page = await context.newPage()
  const errors = []
  page.on("pageerror", (error) => errors.push(error.message))
  return { context, page, errors }
}

const host = ".terminal-host"
const text = (page) => page.evaluate((host) => document.querySelector(host).paperboatTerminalText(), host)
const state = (page) => page.locator(host).getAttribute("data-terminal-history")
const scroll = (page) =>
  page.locator(host).evaluate((el) => ({ top: el.scrollTop, below: el.scrollHeight - el.scrollTop - el.clientHeight }))
const complete = (page) => page.locator(`${host}[data-terminal-history="complete"]`).waitFor()
const expect = (ok, detail) => {
  if (!ok) throw new Error(typeof detail === "string" ? detail : JSON.stringify(detail))
}
const steps = (name, page) => async (what, test) => {
  try {
    await test()
    console.log(`PASS  ${name} / ${what}`)
  } catch (error) {
    failed++
    console.log(`FAIL  ${name} / ${what}  (${error.message.split("\n").slice(0, 8).join(" | ")})`)
    if (out) await page.screenshot({ path: `${out}/failed-${name}-${failed}.png` })
  }
}
const painted = async (page) => {
  await page.waitForFunction(
    (host) => document.querySelector(host)?.paperboatTerminalText?.().includes("entry 20000"),
    host,
  )
}

async function desktop() {
  const { context, page, errors } = await open({ viewport: { width: 1440, height: 900 } })
  const step = steps("history", page)
  const began = Date.now()
  await page.goto(`${origin}/terminals/term_1`)
  await painted(page)
  const first = Date.now() - began
  await step("the screen shows before the history", async () => {
    expect((await state(page)) === "loading" && !(await text(page)).includes("entry 00001"), await state(page))
  })
  await step("keys typed while it loads are not held up", async () => {
    await page.locator(`${host} textarea`).focus()
    const pressed = await page.evaluate(() => Date.now())
    await page.keyboard.type("k")
    await page.waitForFunction(() => window.stubLog.some((entry) => entry.kind === "input"))
    const took = (await page.evaluate(() => window.stubLog.find((entry) => entry.kind === "input").at)) - pressed
    console.log(`      a key reached the machine after ${took} ms`)
    expect(took < 250, `${took} ms`)
  })
  await step("someone scrolled up is not moved, and the history waits", async () => {
    await page.locator(host).evaluate((el) => (el.scrollTop = el.scrollHeight - el.clientHeight - 600))
    const before = await scroll(page)
    await page.waitForFunction(() => window.stubLog.filter((entry) => entry.kind === "history").length >= 3)
    await page.waitForTimeout(3000)
    const after = await scroll(page)
    expect((await state(page)) === "loading" && Math.abs(after.top - before.top) <= 2, {
      before,
      after,
      state: await state(page),
    })
  })
  await step("back at the bottom, all 20,000 lines are above", async () => {
    await page.locator(host).evaluate((el) => (el.scrollTop = el.scrollHeight))
    await complete(page)
    const rows = (await text(page)).split("\n")
    expect(rows[0].startsWith("entry 00001 ") && rows.filter((row) => row.startsWith("entry ")).length === 20_000, [
      rows[0],
      rows.length,
    ])
    expect(rows.at(-1) === "$ k", rows.at(-1))
    await page.waitForTimeout(300)
    expect((await scroll(page)).below < 5, await scroll(page))
    await page.locator(host).evaluate((el) => (el.scrollTop = 0))
    await page.locator(".term-row", { hasText: "entry 00001 " }).waitFor()
    await page.locator(host).evaluate((el) => (el.scrollTop = el.scrollHeight))
  })
  await step("search finds an old line and scrolls to it, and keys go back to the terminal", async () => {
    const inputs = () => page.evaluate(() => window.stubLog.filter((entry) => entry.kind === "input").length)
    const sent = await inputs()
    await page.keyboard.press("Control+Shift+F")
    const field = page.getByRole("textbox", { name: "Search terminal" })
    await field.waitFor()
    await page.keyboard.type("needle")
    await page.getByRole("status").filter({ hasText: "1 of 1" }).waitFor()
    await page.locator(".term-row", { hasText: "the needle is here" }).waitFor()
    if (out) await page.screenshot({ path: `${out}/light-1440-search.png` })
    expect((await inputs()) === sent, "the field's keys reached the shell")
    await field.fill("entry 0199")
    await page.getByRole("status").filter({ hasText: "1 of 10" }).waitFor()
    await page.locator(".term-row", { hasText: "entry 01999 " }).waitFor()
    await page.keyboard.press("Enter")
    await page.getByRole("status").filter({ hasText: "2 of 10" }).waitFor()
    await field.fill("ENTRY")
    await page.getByRole("status").filter({ hasText: "More than 10,000" }).waitFor()
    await page.getByRole("button", { name: "Match case" }).click()
    await page.getByRole("status").filter({ hasText: "No matches" }).waitFor()
    await page.keyboard.press("Escape")
    await field.waitFor({ state: "detached" })
    await page.keyboard.type("z")
    await page.waitForFunction((sent) => window.stubLog.filter((entry) => entry.kind === "input").length > sent, sent)
  })
  await step("the button in the bar opens and closes it", async () => {
    await page.getByRole("button", { name: "Search", exact: true }).click()
    await page.getByRole("search").waitFor()
    await page.getByRole("button", { name: "Close search" }).click()
    await page.getByRole("search").waitFor({ state: "detached" })
  })
  await step("a reload measures the whole load", async () => {
    const from = Date.now()
    await page.reload()
    await painted(page)
    const screen = Date.now() - from
    await complete(page)
    console.log(
      `      screen after ${first} ms then ${screen} ms; all 20,000 lines after ${Date.now() - from} ms (the stub waits 150 ms a page); ` +
        `longest task ${Math.round(await page.evaluate(() => window.longest))} ms`,
    )
    const heap = await page.evaluate(() => performance.memory?.usedJSHeapSize ?? 0)
    console.log(`      page JS heap ${(heap / 2 ** 20).toFixed(0)} MiB`)
  })
  expect(errors.length === 0, errors)
  await context.close()
}

async function pictures() {
  if (!out) return
  const phone = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, hasTouch: true, isMobile: true }
  for (const colorScheme of ["light", "dark"])
    for (const [width, options] of [
      [1440, { viewport: { width: 1440, height: 900 } }],
      [390, phone],
    ]) {
      const { context, page } = await open({ ...options, colorScheme }, { lines: 2000, pageMs: 0 })
      await page.goto(`${origin}/terminals/term_1`)
      await complete(page)
      if (width === 390) {
        await page.getByRole("button", { name: "More" }).click()
        await page.getByRole("menuitem", { name: "Search" }).click()
      } else await page.getByRole("button", { name: "Search", exact: true }).click()
      await page.getByRole("textbox", { name: "Search terminal" }).fill("entry 0199")
      await page.getByRole("status").filter({ hasText: "1 of 10" }).waitFor()
      await page.mouse.move(width / 2, 600)
      await page.waitForTimeout(700)
      await page.screenshot({ path: `${out}/${colorScheme}-${width}-search.png` })
      await context.close()
    }
}

for (const run of [desktop, pictures]) {
  try {
    await run()
  } catch (error) {
    failed++
    console.log(`FAIL  ${run.name}  (${error.message.split("\n")[0]})`)
  }
}
await browser.close()
process.exit(failed ? 1 : 0)
