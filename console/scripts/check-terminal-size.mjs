// One terminal open here and on a phone, against scripts/pages-stub.mjs (its header says how to start the stub and the
// console): the page is drawn at the size the machine has, offers this window's own size, and never the phone's.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-terminal-size.mjs
import { machineTicket } from "./machine-stub.mjs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"

// The machine's side, in place of the page's encryption worker: the last active window has the size (window_size.go). It
// prints every size this window offers; the key "p" stands for a touch on the phone, which is 45 by 30.
function worker() {
  let callback
  let sequence = 0
  let batch = 0
  let ours = false // whether this window was the last active one
  let offered
  let size = "30;45"
  const send = (event) =>
    self.postMessage({
      type: "events",
      callbackID: callback,
      batch: { id: ++batch, events: [{ connection_id: "one", ...event }] },
    })
  const output = (channel, text) => {
    const data = new TextEncoder().encode(text)
    const start_sequence = String(sequence)
    sequence += data.length
    send({ type: "output", channel, data, start_sequence, next_sequence: String(sequence) })
  }
  const apply = () => {
    const next = ours ? offered : "30;45"
    if (!next || next === size) return
    size = next
    output(2, `\x1b[8;${size}t`)
  }
  const methods = {
    ready: () => null,
    createIdentity: () => ({ id: "identity", public_key_sha256: "0".repeat(64) }),
    inspectRoot: () => ({ root_key_id: "key_stub", fingerprint: "0".repeat(64) }),
    connect: (_, callbackID) => {
      callback = callbackID
      setTimeout(
        () =>
          send({
            type: "attached",
            role: "owner",
            columns: 45,
            rows: 30,
            screen: new TextEncoder().encode("ready"),
            screen_sequence: "0",
          }),
        20,
      )
      return { id: "one" }
    },
    resize: ([, columns, rows]) => {
      offered = `${rows};${columns}`
      output(1, `\r\noffered ${columns}x${rows}.`)
      apply()
    },
    activity: () => {
      ours = true
      apply()
    },
    sendInput: ([, data]) => {
      ours = new TextDecoder().decode(data) !== "p"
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
await browser.close()
process.exit(failed ? 1 : 0)
