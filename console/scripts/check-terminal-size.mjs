// One terminal open here and on a phone, against scripts/pages-stub.mjs (its header says how to start the stub and the
// console): the page is drawn at the size the machine has, offers this window's own size, and never the phone's.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-terminal-size.mjs
import { machineTicket } from "./machine-stub.mjs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"

// The machine's side, in place of the page's encryption worker: the last active window has the size (window_size.go). It
// prints every size this window offers. Keys say what happens next: "p" a touch on the phone, which is 45 by 30; "s" the
// screen sent again, as after a flood; "a" no other window is attached; "l" the next size is taken without a word; "x"
// the next activity fails; "r" the link drops and the machine still holds the old one, with its size.
function worker() {
  let callback
  let connection = 0
  let sequence = 0
  let batch = 0
  let ours = false // whether this window was the last active one
  let offered
  let size = "30;45"
  let held = "30;45" // what another window holds while this one is not the last active
  let lost = false
  let failing = false
  const send = (event) =>
    self.postMessage({
      type: "events",
      callbackID: callback,
      batch: { id: ++batch, events: [{ connection_id: `connection_${connection}`, ...event }] },
    })
  const output = (channel, text) => {
    const data = new TextEncoder().encode(text)
    const start_sequence = String(sequence)
    sequence += data.length
    send({ type: "output", channel, data, start_sequence, next_sequence: String(sequence) })
  }
  const apply = () => {
    const next = ours ? offered : held
    if (!next || next === size) return
    size = next
    if (lost) lost = false
    else output(2, `\x1b[8;${size}t`)
  }
  // The size beside the screen is the first attach's, as the worker sends it (terminal_js.go, finishResync).
  const attached = (beside) => {
    const [rows, columns] = beside.split(";").map(Number)
    const screen = new TextEncoder().encode(`\x1b[8;${size}tready`)
    send({ type: "attached", role: "owner", columns, rows, screen, screen_sequence: String(sequence) })
  }
  const methods = {
    ready: () => null,
    createIdentity: () => ({ id: "identity", public_key_sha256: "0".repeat(64) }),
    inspectRoot: () => ({ root_key_id: "key_stub", fingerprint: "0".repeat(64) }),
    connect: (_, callbackID) => {
      callback = callbackID
      connection++
      setTimeout(() => attached(size), 20)
      return { id: `connection_${connection}` }
    },
    resync: () => {
      setTimeout(() => attached("30;45"), 50)
    },
    resize: ([, columns, rows]) => {
      offered = `${rows};${columns}`
      output(1, `\r\noffered ${columns}x${rows}.`)
      apply()
    },
    activity: () => {
      if (failing) {
        failing = false
        return { error: "activity_failed", message: "Terminal activity could not be sent." }
      }
      ours = true
      apply()
    },
    sendInput: ([, data]) => {
      const key = new TextDecoder().decode(data)
      if (key === "s") return setTimeout(() => attached("30;45"), 20) && undefined
      if (key === "a") {
        const participants = [{ attachment_id: "attachment_own", account_id: "acc_0", role: "owner" }]
        const payload = { event: "participants", session_id: "term_1", participants }
        return send({ type: "event", capability: "terminal.v1", payload })
      }
      if (key === "l") return void (lost = true)
      if (key === "x") return void (failing = true)
      if (key === "r") {
        held = size
        ours = false
        return send({ type: "state", state: "reconnecting", code: "connection_lost" })
      }
      ours = key !== "p"
      if (!ours) held = "30;45"
      apply()
    },
  }
  self.onmessage = ({ data }) => {
    if (data.type === "call")
      self.postMessage({ type: "result", id: data.id, value: methods[data.method]?.(data.args, data.callbackID) })
  }
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
context.setDefaultTimeout(8000)
await context.addCookies(
  Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([name, value]) => ({
    name,
    value,
    url: origin,
  })),
)
await context.route("**/terminal/browser-terminal-worker.js*", (route) =>
  route.fulfill({ contentType: "text/javascript", body: `(${worker})()` }),
)
const page = await context.newPage()
await context.route("**/api/v1/terminal-sessions/*/browser-ticket", async (route) => {
  const session = await context.request
    .get(route.request().url().replace("/browser-ticket", "/sharing"))
    .then((r) => r.json())
  await route.fulfill({ json: { data: { ...machineTicket(session.data.target.machine_id), role: "owner" } } })
})
/** The rows drawn, and the last size this window offered. */
const state = () =>
  page.evaluate(() => {
    const host = document.querySelector(".terminal-host")
    const offers = [...host.paperboatTerminalText().matchAll(/offered (\d+)x(\d+)\./g)]
    return {
      drawn: host.querySelectorAll(".term-row:not(.term-scrollback-row)").length,
      offers: offers.length,
      columns: Number(offers.at(-1)?.[1]),
      rows: Number(offers.at(-1)?.[2]),
    }
  })
const until = async (what) => {
  let now
  for (let tries = 0; tries < 40; tries++) {
    now = await state()
    if (what(now)) return now
    await page.waitForTimeout(100)
  }
  throw new Error(JSON.stringify(now))
}
let failed = 0
const step = async (what, test) => {
  try {
    await test()
    console.log(`PASS  terminal-size / ${what}`)
  } catch (error) {
    failed++
    console.log(`FAIL  terminal-size / ${what}  (${error.message.split("\n")[0]})`)
  }
}
const focus = () => page.evaluate(() => window.dispatchEvent(new Event("focus")))
const click = () => page.locator(".terminal-host").click({ position: { x: 5, y: 5 } })
const phone = () => page.locator(".terminal-host textarea").press("p")
const hint = page.getByRole("button", { name: "Sized by another window" })

await page.goto(`${origin}/terminals/term_1`)
await page.waitForFunction(() => document.querySelector(".terminal-host")?.paperboatTerminalText?.().includes("ready"))
let own
await step(
  "opened while the phone has the size: drawn at the phone's, this window's offered, and the page says so",
  async () => {
    own = await until((now) => now.offers > 0)
    await hint.waitFor()
    own = await state()
    if (own.drawn !== 30 || own.columns <= 45 || own.rows <= 30) throw new Error(JSON.stringify(own))
    if (process.env.SHOT) await page.screenshot({ path: process.env.SHOT })
  },
)
await step("in a light browser the frame around the terminal is light too", async () => {
  const [frame, line] = await page.evaluate(() =>
    ["[data-terminal-phase]", ".terminal-host"].map(
      (at) => getComputedStyle(document.querySelector(at)).backgroundColor,
    ),
  )
  if (frame !== line) throw new Error(`the frame is ${frame}, the terminal ${line}`)
})
await step("focus leaves the phone its size", async () => {
  await focus()
  await page.waitForTimeout(500)
  const now = await state()
  if (now.drawn !== 30) throw new Error(JSON.stringify(now))
})
await step("a click gives it this window's size", async () => {
  await click()
  await until((now) => now.drawn === own.rows)
  await hint.waitFor({ state: "hidden" })
})
await step("a touch on the phone gives it the phone's, and the hint gives this window's back", async () => {
  await phone()
  await until((now) => now.drawn === 30)
  await hint.click()
  const now = await until((now) => now.drawn === own.rows)
  if (now.columns !== own.columns) throw new Error(JSON.stringify(now))
})
await step("a smaller window is drawn at its new size, without the hint", async () => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await until((now) => now.drawn < own.rows && now.drawn === now.rows)
  await page.waitForTimeout(700)
  if (await hint.isVisible()) throw new Error("the page says another window has the size")
})
await step("a window resized while the phone has the size only offers it", async () => {
  await phone()
  await until((now) => now.drawn === 30)
  await page.setViewportSize({ width: 1280, height: 900 })
  const now = await until((now) => now.rows === own.rows)
  if (now.drawn !== 30) throw new Error(JSON.stringify(now))
})
const key = (name) => page.locator(".terminal-host textarea").press(name)
const quiet = async () => {
  await page.waitForTimeout(1500)
  if (await hint.isVisible()) throw new Error("the page says another window has the size")
}
await step("a screen the machine sends again is drawn at the size it names, not the first attach's", async () => {
  await click()
  await until((now) => now.drawn === own.rows)
  await key("s")
  await quiet()
  const now = await state()
  if (now.drawn !== own.rows) throw new Error(JSON.stringify(now))
})
await step("a button that cannot take the size says so", async () => {
  await phone()
  await until((now) => now.drawn === 30)
  await key("x")
  await hint.click()
  await page.getByText("Couldn’t resize the terminal").waitFor()
  await click()
  await until((now) => now.drawn === own.rows)
})
await step("a link that drops while the window changes takes the size back from its own old connection", async () => {
  await key("r")
  await page.setViewportSize({ width: 1100, height: 800 })
  await until((now) => now.drawn === now.rows && now.rows < own.rows)
  await quiet()
})
await step("the only window asks again for a size it was never told, without the hint", async () => {
  await key("a")
  await key("l")
  await page.setViewportSize({ width: 1280, height: 900 })
  await until((now) => now.rows === own.rows)
  await quiet()
  // The screen sent again is the machine's: the size offered last has come back with it.
  const now = await state()
  if (now.drawn !== own.rows) throw new Error(JSON.stringify(now))
})
await step("a change of zoom alone offers the size the cells now give", async () => {
  const session = await context.newCDPSession(page)
  const before = await state()
  await session.send("Emulation.setDeviceMetricsOverride", {
    width: 1280,
    height: 900,
    deviceScaleFactor: 1.5,
    mobile: false,
  })
  const [columns, rows] = await page.locator(".terminal-host").evaluate((host) => {
    const style = getComputedStyle(host)
    const cell = (name) => Number.parseFloat(style.getPropertyValue(name))
    return [
      Math.floor(host.clientWidth / cell("--term-cell-width")),
      Math.floor(host.clientHeight / cell("--term-row-height")),
    ]
  })
  await page.waitForTimeout(700)
  const now = await state()
  if (now.columns !== columns || now.rows !== rows) throw new Error(JSON.stringify({ before, now, columns, rows }))
})
await browser.close()
process.exit(failed ? 1 : 0)
