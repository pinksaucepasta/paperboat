// Split panes in the terminal page, against scripts/pages-stub.mjs (its header says how to start the stub and the
// console): split by menu and shortcut, what goes to which pane, dividers, one pane big, what a reload brings back,
// closing, dragging tabs and panes and the menus that do the same, a split on another machine, Ctrl+C with text
// selected, a narrow screen and blocked storage.
//   ORIGIN=http://127.0.0.1:3171 PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [OUT=<dir for pictures>] \
//     node scripts/check-terminal-panes.mjs
import { mkdirSync } from "node:fs"
import { machineTicket } from "./machine-stub.mjs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const out = process.env.OUT
if (out) mkdirSync(out, { recursive: true })
const startMs = 1200 // how long the stubbed server takes to start a shell
let failed = 0

// The machines' side, in place of the page's encryption worker. It tells the page what each terminal was sent.
function worker() {
  const told = new BroadcastChannel("stub")
  const connections = new Map()
  // The page has a program write something, such as a window title.
  new BroadcastChannel("stub-program").onmessage = ({ data }) => {
    for (const connection of connections.values())
      if (connection.terminal === data.terminal) output(connection, data.text, 1)
  }
  const output = (connection, text, channel = 2) => {
    const data = new TextEncoder().encode(text)
    const start_sequence = String(connection.sequence)
    connection.sequence += data.length
    send(connection, { type: "output", channel, data, start_sequence, next_sequence: String(connection.sequence) })
  }
  const prompt = "\x1b[32mana@homelab\x1b[0m:\x1b[34m~/src/api\x1b[0m$ "
  let last = 0
  const send = (connection, event) =>
    self.postMessage({
      type: "events",
      callbackID: connection.callback,
      batch: { id: ++connection.batch, events: [{ connection_id: connection.id, ...event }] },
    })
  const methods = {
    ready: () => null,
    createIdentity: () => ({ id: `identity_${++last}`, public_key_sha256: "0".repeat(64) }),
    inspectRoot: () => ({ root_key_id: "key_stub", fingerprint: "0".repeat(64) }),
    connect: ([, config], callback) => {
      const connection = {
        id: `connection_${++last}`,
        terminal: config.terminal_session_id,
        callback,
        batch: 0,
        sequence: 0,
        size: "",
      }
      connections.set(connection.id, connection)
      const screen = new TextEncoder().encode(
        `ready ${connection.terminal}\r\n${prompt}go test ./...\r\nok  \tapi/auth\t0.412s\r\nok  \tapi/store\t1.038s\r\n${prompt}`,
      )
      setTimeout(
        () =>
          send(connection, { type: "attached", role: "owner", columns: 80, rows: 24, screen, screen_sequence: "0" }),
        20,
      )
      const payload = {
        event: "participants",
        session_id: connection.terminal,
        participants: [],
        title: "",
        started_in: "/home/ana",
        current_directory: "/home/ana/src/api",
        foreground_process: "bash",
      }
      setTimeout(() => send(connection, { type: "event", capability: "terminal.v1", payload }), 40)
      return { id: connection.id }
    },
    resize: ([id, columns, rows]) => {
      const connection = connections.get(id)
      told.postMessage({ terminal: connection.terminal, kind: "size", value: `${columns}x${rows}` })
      const size = `${rows};${columns}`
      if (size === connection.size) return
      connection.size = size
      output(connection, `\x1b[8;${size}t`)
      output(connection, `\r\x1b[K${prompt}`, 1) // as a shell does on every resize
    },
    sendInput: ([id, data]) =>
      told.postMessage({
        terminal: connections.get(id).terminal,
        kind: "input",
        value: new TextDecoder().decode(data),
      }),
    fileRequest: ([id]) => {
      told.postMessage({ terminal: connections.get(id).terminal, kind: "file", value: "" })
      return { error: "file_transfer_failed", message: "The stub takes no files." }
    },
    hashFile: () => ({ sha256: "0".repeat(64) }),
  }
  self.onmessage = ({ data }) => {
    if (data.type === "call")
      self.postMessage({ type: "result", id: data.id, value: methods[data.method]?.(data.args, data.callbackID) ?? {} })
  }
}

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })

/** A page on the stub, with what it did: shells started and closed, connections opened, script errors. */
async function open(options, { blocked = false } = {}) {
  const context = await browser.newContext(options)
  context.setDefaultTimeout(8000)
  await context.addCookies(
    Object.entries({ "pb-dev-session": "rows", "pb-workspace": "personal" }).map(([name, value]) => ({
      name,
      value,
      url: origin,
    })),
  )
  await context.addInitScript((blocked) => {
    window.stubLog = []
    new BroadcastChannel("stub").onmessage = ({ data }) => window.stubLog.push(data)
    if (blocked)
      for (const method of ["getItem", "setItem", "removeItem"])
        Storage.prototype[method] = () => {
          throw new DOMException("blocked", "SecurityError")
        }
  }, blocked)
  const seen = { starts: [], closes: [], tickets: [], errors: [] }
  await context.route("**/terminal/browser-terminal-worker.js*", (route) =>
    route.fulfill({ contentType: "text/javascript", body: `(${worker})()` }),
  )
  await context.route(/\/api\/v1\/machines\/[^/]+\/terminal-sessions/, async (route) => {
    if (route.request().method() !== "POST") return route.continue()
    if (route.request().url().includes("/close")) seen.closes.push(route.request().url())
    else {
      seen.starts.push(route.request().headers()["idempotency-key"])
      await new Promise((resolve) => setTimeout(resolve, startMs))
    }
    return route.continue()
  })
  await context.route("**/api/v1/terminal-sessions/*/browser-ticket", async (route) => {
    const session = await context.request
      .get(route.request().url().replace("/browser-ticket", "/sharing"))
      .then((r) => r.json())
    seen.tickets.push(session.data.id)
    await route.fulfill({ json: { data: { ...machineTicket(session.data.target.machine_id), role: "owner" } } })
  })
  const page = await context.newPage()
  page.on("pageerror", (error) => seen.errors.push(error.message))
  return { context, page, seen }
}

const shown = '[role="tabpanel"]:not([inert])'
/** The panes of the shown tab: id, place, whether it is seen and has the keyboard. */
const panes = (page) =>
  page.locator(`${shown} [data-pane]`).evaluateAll((list) =>
    list
      .map((pane) => {
        const { x, y, width, height } = pane.getBoundingClientRect()
        return {
          id: pane.dataset.pane,
          x,
          y,
          width,
          height,
          visible: pane.checkVisibility({ visibilityProperty: true }),
          active: pane.hasAttribute("data-pane-active"),
        }
      })
      .sort((a, b) => a.x - b.x || a.y - b.y),
  )
const active = async (page) => (await panes(page)).find((pane) => pane.active)
const log = (page, kind, from = 0) =>
  page.evaluate(([kind, from]) => window.stubLog.slice(from).filter((entry) => entry.kind === kind), [kind, from])
const mark = (page) => page.evaluate(() => window.stubLog.length)
/** The terminal's program writes `text`. */
const program = (page, terminal, text) =>
  page.evaluate(
    (data) => {
      const channel = new BroadcastChannel("stub-program")
      channel.postMessage(data)
      channel.close()
    },
    { terminal, text },
  )
const settle = (page) => page.waitForTimeout(700)
/** Every pane of the shown tab has its screen, and the one with the keyboard holds the focus. */
const ready = async (page, count) => {
  await page.waitForFunction(
    ([shown, count]) => {
      const list = [...document.querySelectorAll(`${shown} [data-pane]`)]
      return (
        list.length === count &&
        list.every(
          (pane) =>
            pane.dataset.pane && pane.querySelector(".terminal-host")?.paperboatTerminalText?.().includes("ready"),
        ) &&
        document.querySelector(`${shown} [data-pane-active]`)?.contains(document.activeElement)
      )
    },
    [shown, count],
  )
  await settle(page)
}
/** The terminals the input since `from` reached, with what each got. */
const typed = async (page, from) => {
  const got = {}
  for (const { terminal, value } of await log(page, "input", from)) got[terminal] = (got[terminal] ?? "") + value
  return got
}
const same = (a, b) =>
  a.length === b.length &&
  a.every(
    (pane, i) => pane.id === b[i].id && ["x", "y", "width", "height"].every((k) => Math.abs(pane[k] - b[i][k]) <= 2),
  )
const expect = (ok, detail) => {
  if (!ok) throw new Error(typeof detail === "string" ? detail : JSON.stringify(detail))
}
const steps = (name, page) => async (what, test) => {
  try {
    await test()
    console.log(`PASS  ${name} / ${what}`)
  } catch (error) {
    failed++
    console.log(`FAIL  ${name} / ${what}  (${error.message.split("\n")[0]})`)
    if (out) await page.screenshot({ path: `${out}/failed-${name}-${failed}.png` })
    await page.keyboard.press("Escape")
  }
}
const handle = (page, orientation) =>
  page.locator(`${shown} [data-slot="resizable-handle"][aria-orientation="${orientation}"]`).first()
const drag = async (page, locator, dx) => {
  const box = await locator.boundingBox()
  const [x, y] = [box.x + box.width / 2, box.y + box.height / 2]
  await page.mouse.move(x, y)
  await page.mouse.down()
  await page.mouse.move(x + dx, y, { steps: 20 })
  await page.mouse.up()
  await settle(page)
}

async function desktop() {
  const { context, page, seen } = await open({ viewport: { width: 1440, height: 900 } })
  const step = steps("desktop", page)
  const button = (name) => page.getByRole("button", { name, exact: true })
  await page.goto(`${origin}/terminals/term_1`)
  await ready(page, 1)

  await step("one pane has no line of its own: the terminal reaches the bottom of the window", async () => {
    expect((await page.getByRole("button", { name: /^Close .* pane$/ }).count()) === 0, "a pane close button")
    expect((await page.getByText("End-to-end encrypted").count()) === 0, "the old line")
    const { y, height } = await page.locator(`${shown} [data-terminal-phase]`).boundingBox()
    expect(Math.abs(y + height - 900) < 1, { y, height })
    expect((await button("Zoom pane").count()) === 0, "a zoom button")
    expect((await page.getByRole("button", { name: /^Split/ }).count()) === 0, "the bar has a split button")
  })
  await step("Split right shows the new pane at once and it takes keys before the shell has started", async () => {
    const from = await mark(page)
    await tabMenu(page)
    await page.getByRole("menuitem", { name: "Split right" }).click()
    await page.getByRole("menuitem", { name: "On this machine" }).click()
    await page.waitForFunction(
      (shown) => document.querySelector(`${shown} [data-pane-active][data-pane=""]`)?.contains(document.activeElement),
      shown,
    )
    await page.keyboard.type("early")
    await ready(page, 2)
    const [left, right] = await panes(page)
    expect(right.active && right.x >= left.x + left.width && Math.abs(left.width - right.width) <= 2, [left, right])
    const got = await typed(page, from)
    expect(got[right.id] === "early" && Object.keys(got).length === 1, got)
    expect(seen.starts.length === 1 && seen.tickets.length === 2, seen)
    expect(new URL(page.url()).pathname === `/terminals/${right.id}`, page.url())
  })
  await step("a tab is called by the program and its folder, then live by the title a program sets", async () => {
    const { id } = await active(page)
    const chip = page.getByRole("tab", { selected: true })
    const says = (text) =>
      page.waitForFunction(
        (text) =>
          document.querySelector('[role="tab"][aria-selected="true"]')?.innerText === text &&
          document.title.startsWith(text),
        text,
      )
    await says("bash · api")
    const width = (await chip.boundingBox()).width
    await program(page, id, "\x1b]2;Fix the retry test and then tell me everything that you changed on the way\x07")
    await page.waitForFunction(() => document.title.startsWith("Fix the retry test"))
    expect((await chip.boundingBox()).width === width, "the tab changed its width")
    await program(page, id, "\x1b]2;a\u202eb\x07")
    await says("ab")
    await page.locator(`${shown} [data-pane="${id}"]`).getByText("ab", { exact: true }).waitFor()
    await program(page, "term_1", "\x1b]2;not this\x07")
    await settle(page)
    expect((await page.getByText("not this").count()) === 0, "a title took the place of a name a person chose")
    await program(page, id, "\x1b]2;\x07")
    await says("bash · api")
  })
  await step("Ctrl+Shift+E splits the pane down", async () => {
    await page.keyboard.press("Control+Shift+E")
    await ready(page, 3)
    const [left, top, bottom] = await panes(page)
    expect(
      bottom.active &&
        Math.abs(top.x - bottom.x) <= 2 &&
        bottom.y >= top.y + top.height &&
        left.height > top.height + bottom.height - 2,
      [left, top, bottom],
    )
    expect(seen.starts.length === 2 && new Set(seen.starts).size === 2, seen.starts)
  })
  await step("keys and a paste go to the pane with the keyboard only, the others are dimmed", async () => {
    const from = await mark(page)
    const id = (await active(page)).id
    await page.keyboard.type("x")
    await page.evaluate(() => {
      const data = new DataTransfer()
      data.setData("text/plain", "pasted")
      document.activeElement.dispatchEvent(
        new ClipboardEvent("paste", { clipboardData: data, bubbles: true, cancelable: true }),
      )
    })
    await settle(page)
    const got = await typed(page, from)
    expect(got[id] === "xpasted" && Object.keys(got).length === 1, got)
    const opacity = await page
      .locator(`${shown} [data-pane] .terminal-host`)
      .evaluateAll((list) => list.map((host) => getComputedStyle(host).opacity))
    expect(opacity.filter((one) => one === "1").length === 1, opacity)
  })
  await step("Ctrl+Alt+arrows move between panes, and the bar, title and address follow", async () => {
    await page.keyboard.press("Control+Alt+ArrowLeft")
    await settle(page)
    const now = await active(page)
    expect(now.id === "term_1", now)
    const from = await mark(page)
    await page.keyboard.type("y")
    await settle(page)
    expect(JSON.stringify(await typed(page, from)) === '{"term_1":"y"}', await typed(page, from))
    expect(
      (await page.title()).startsWith("api server") && new URL(page.url()).pathname === "/terminals/term_1",
      page.url(),
    )
    await page.locator("header").getByText("api server").waitFor()
    await page.keyboard.press("Control+Alt+ArrowRight")
    await settle(page)
    expect((await active(page)).id !== "term_1", "still on the first pane")
  })
  await step("a click gives a pane the keyboard", async () => {
    await page.locator(`${shown} [data-pane="term_1"] .terminal-host`).click({ position: { x: 20, y: 60 } })
    await settle(page)
    const from = await mark(page)
    await page.keyboard.type("z")
    await settle(page)
    expect(JSON.stringify(await typed(page, from)) === '{"term_1":"z"}', await typed(page, from))
  })
  await step("a dropped file goes to the pane under the pointer, not the one with the keyboard", async () => {
    const under = (await panes(page)).at(-1)
    const from = await mark(page)
    await page.evaluate(
      ({ x, y }) => {
        const data = new DataTransfer()
        data.items.add(new File(["hello"], "note.txt", { type: "text/plain" }))
        const target = document.elementFromPoint(x, y)
        for (const type of ["dragenter", "dragover", "drop"])
          target.dispatchEvent(new DragEvent(type, { dataTransfer: data, bubbles: true, cancelable: true }))
      },
      { x: under.x + under.width / 2, y: under.y + under.height / 2 },
    )
    await page.waitForFunction((from) => window.stubLog.slice(from).some((entry) => entry.kind === "file"), from)
    const got = [...new Set((await log(page, "file", from)).map((entry) => entry.terminal))]
    expect(got.length === 1 && got[0] === under.id, { got, under: under.id })
  })
  await step("a drag of the divider changes both sides' offered sizes, a few times each", async () => {
    const before = await panes(page)
    const from = await mark(page)
    await drag(page, handle(page, "vertical"), -200)
    const after = await panes(page)
    expect(after[0].width < before[0].width - 150 && after[1].width > before[1].width + 150, { before, after })
    const sizes = await log(page, "size", from)
    for (const pane of after) {
      const offered = sizes.filter((entry) => entry.terminal === pane.id)
      expect(offered.length >= 1 && offered.length <= 3, { pane: pane.id, offered })
    }
    expect(seen.tickets.length === 3, seen.tickets)
    // The keyboard is back in the terminal that had it.
    const id = (await active(page)).id
    const keys = await mark(page)
    await page.keyboard.type("q")
    await settle(page)
    expect(JSON.stringify(await typed(page, keys)) === JSON.stringify({ [id]: "q" }), await typed(page, keys))
  })
  await step("a double click on the divider makes its two sides equal", async () => {
    // Away from the middle, where the other divider meets this one.
    await handle(page, "vertical").dblclick({ position: { x: 0, y: 100 } })
    await settle(page)
    const [left, right] = await panes(page)
    expect(Math.abs(left.width - right.width) <= 3, [left, right])
  })
  await step("the divider moves with the keyboard", async () => {
    const before = await panes(page)
    await handle(page, "horizontal").focus()
    await page.keyboard.press("ArrowDown")
    await settle(page)
    const after = await panes(page)
    expect(after[1].height > before[1].height + 10, { before, after })
  })
  await step("one pane big and back: the others keep their size and nothing reconnects", async () => {
    await page.locator(`${shown} [data-pane="term_1"] .terminal-host`).click({ position: { x: 20, y: 60 } })
    await settle(page)
    const before = await panes(page)
    const from = await mark(page)
    await page.keyboard.press("Control+Shift+Enter")
    await settle(page)
    const big = await panes(page)
    const area = await page.locator(shown).boundingBox()
    const one = big.find((pane) => pane.visible)
    expect(
      big.filter((pane) => pane.visible).length === 1 && one.id === "term_1" && Math.abs(one.width - area.width) <= 2,
      big,
    )
    expect(
      same(
        big.filter((pane) => !pane.visible),
        before.filter((pane) => pane.id !== "term_1"),
      ),
      { before, big },
    )
    expect((await button("Zoom pane").getAttribute("aria-pressed")) === "true", "the button is not pressed")
    if (out) await page.screenshot({ path: `${out}/light-1440-big.png` })
    await button("Zoom pane").click()
    await settle(page)
    expect(same(await panes(page), before), await panes(page))
    const others = (await log(page, "size", from)).filter((entry) => entry.terminal !== "term_1")
    expect(others.length === 0 && seen.tickets.length === 3, { others, tickets: seen.tickets })
  })
  await step("moving to another pane ends it", async () => {
    await page.keyboard.press("Control+Shift+Enter")
    await settle(page)
    await page.keyboard.press("Control+Alt+ArrowRight")
    await settle(page)
    expect(
      (await panes(page)).every((pane) => pane.visible),
      await panes(page),
    )
  })
  await step("a shortcut does nothing inside a dialog", async () => {
    await button("Share").click()
    await page.getByRole("dialog").waitFor()
    await page.keyboard.press("Control+Shift+O")
    await page.keyboard.press("Escape")
    await page.getByRole("dialog").waitFor({ state: "detached" })
    expect(seen.starts.length === 2 && (await panes(page)).length === 3, seen.starts)
  })
  await step(
    "a reload brings back the panes, their sizes and the one with the keyboard, each connected once",
    async () => {
      await page.locator(`${shown} [data-pane="term_1"] .terminal-host`).click({ position: { x: 20, y: 60 } })
      await drag(page, handle(page, "vertical"), 120)
      const before = await panes(page)
      const [starts, tickets] = [seen.starts.length, seen.tickets.length]
      await page.reload()
      await ready(page, 3)
      const after = await panes(page)
      expect(same(after, before) && after.find((pane) => pane.active).id === "term_1", { before, after })
      expect(seen.starts.length === starts && seen.tickets.length === tickets + 3, {
        starts: seen.starts,
        tickets: seen.tickets,
      })
      const stored = await page.evaluate(() =>
        Object.entries(localStorage).find(([key]) => key.startsWith("pb-terminal-layout:")),
      )
      expect(stored?.[0] === "pb-terminal-layout:acc_0:personal" && !/ticket|ready|ana@/.test(stored[1]), stored)
    },
  )
  await step("the address of a remembered pane shows it; another is added as a tab", async () => {
    const other = (await panes(page)).at(-1).id
    await page.goto(`${origin}/terminals/${other}`)
    await ready(page, 3)
    expect((await active(page)).id === other && (await page.getByRole("tab").count()) === 1, await panes(page))
    await page.goto(`${origin}/terminals/term_2`)
    await ready(page, 1)
    expect((await page.getByRole("tab").count()) === 2, "no second tab")
    await page.getByRole("tab").first().click()
    await ready(page, 3)
  })
  await step("closing a pane leaves the shell running and its neighbour takes the room", async () => {
    const before = await panes(page)
    const tickets = seen.tickets.length
    await page
      .locator(`${shown} [data-pane="${before.at(-1).id}"]`)
      .getByRole("button", { name: /^Close .* pane$/ })
      .click()
    await ready(page, 2)
    const after = await panes(page)
    expect(Math.abs(after[1].height - before[0].height) <= 2, { before, after })
    expect(seen.closes.length === 0 && seen.tickets.length === tickets, seen)
    await page
      .locator(`${shown} [data-pane="${after[1].id}"]`)
      .getByRole("button", { name: /^Close .* pane$/ })
      .click()
    await ready(page, 1)
    expect(
      (await page.getByRole("button", { name: /^Close .* pane$/ }).count()) === 0,
      "a single pane still has its close button",
    )
  })
  await step("a remembered terminal that has ended is dropped", async () => {
    await page.evaluate(() => {
      const tree = { direction: "row", children: [{ pane: "term_1" }, { pane: "term_gone" }], sizes: [50, 50] }
      localStorage.setItem(
        "pb-terminal-layout:acc_0:personal",
        JSON.stringify({ tabs: [{ tree, pane: "term_gone" }], active: 0 }),
      )
    })
    await page.goto(`${origin}/terminals/term_1`)
    await ready(page, 1)
    expect((await active(page)).id === "term_1", await panes(page))
  })
  await step("bad stored data is no layout", async () => {
    await page.evaluate(() =>
      localStorage.setItem("pb-terminal-layout:acc_0:personal", '{"tabs":[{"tree":{"direction":"row"}}]}'),
    )
    await page.reload()
    await ready(page, 1)
  })
  expect(seen.errors.length === 0, seen.errors)
  await context.close()
}

/** Presses on `from`, holds the drag over each of `places` for its time, and lets go at the last. */
async function carry(page, from, ...places) {
  const box = await from.boundingBox()
  const [x, y] = [box.x + box.width / 2, box.y + box.height / 2]
  await page.mouse.move(x, y)
  await page.mouse.down()
  await page.mouse.move(x + 12, y, { steps: 4 })
  await page.waitForTimeout(150)
  for (const [to, holdMs = 100] of places) {
    const at = typeof to === "function" ? await to() : to
    await page.mouse.move(at.x, at.y, { steps: 10 })
    await page.mouse.move(at.x + 1, at.y + 1)
    await page.waitForTimeout(holdMs)
  }
  await page.mouse.up()
  await settle(page)
}

/** A point in an element, as parts of its width and height. */
const within = (locator, across, down) => async () => {
  const box = await locator.boundingBox()
  return { x: box.x + box.width * across, y: box.y + box.height * down }
}

async function dragging() {
  const { context, page, seen } = await open({ viewport: { width: 1440, height: 900 } })
  const step = steps("dragging", page)
  const tabs = page.getByRole("tab")
  const order = () => tabs.evaluateAll((list) => list.map((tab) => tab.id))
  const pane = (id) => page.locator(`${shown} [data-pane="${id}"]`)
  const title = (id) => pane(id).locator('[draggable="true"]')
  const strip = page.locator('[role="tablist"]').locator("..")
  const menuOf = async (tab, ...items) => {
    await tab.click({ button: "right" })
    for (const item of items) await page.getByRole("menuitem", { name: item, exact: true }).click()
    await page.getByRole("menuitem").first().waitFor({ state: "detached" })
    await settle(page)
  }
  const beside = async () => {
    const [first, second] = await panes(page)
    expect(second.x >= first.x + first.width && Math.abs(first.y - second.y) <= 2, [first, second])
    return [first.id, second.id]
  }
  const under = async () => {
    const [first, second] = await panes(page)
    expect(second.y >= first.y + first.height && Math.abs(first.x - second.x) <= 2, [first, second])
    return [first.id, second.id]
  }
  await page.goto(`${origin}/terminals/term_1`)
  await ready(page, 1)
  await page.goto(`${origin}/terminals/term_2`)
  await ready(page, 1)

  await step("a tab dragged along the strip moves", async () => {
    const before = await order()
    await carry(page, tabs.nth(1), [within(tabs.nth(0), 0.1, 0.5)])
    expect(JSON.stringify(await order()) === JSON.stringify([...before].reverse()), await order())
    await carry(page, tabs.nth(0), [within(tabs.nth(1), 0.9, 0.5)])
    expect(JSON.stringify(await order()) === JSON.stringify(before), await order())
  })
  const connected = seen.tickets.length
  await step("a tab dragged onto the right half of a terminal splits it, and nothing reconnects", async () => {
    await tabs.nth(0).click()
    await ready(page, 1)
    await carry(page, tabs.nth(1), [within(pane("term_1"), 0.9, 0.5)])
    await ready(page, 2)
    expect(JSON.stringify(await beside()) === '["term_1","term_2"]', await panes(page))
    expect((await tabs.count()) === 1 && (await active(page)).id === "term_2", await panes(page))
    expect(seen.tickets.length === connected && seen.starts.length === 0, seen)
  })
  await step("a pane dragged by its title to another edge is arranged there", async () => {
    await carry(page, title("term_2"), [within(pane("term_1"), 0.5, 0.9)])
    await ready(page, 2)
    expect(JSON.stringify(await under()) === '["term_1","term_2"]', await panes(page))
    await carry(page, title("term_2"), [within(pane("term_1"), 0.1, 0.5)])
    await ready(page, 2)
    expect(JSON.stringify(await beside()) === '["term_2","term_1"]', await panes(page))
  })
  await step("the half a drop would take is marked, and a pane takes no drop from itself", async () => {
    const title2 = await title("term_2").boundingBox()
    await page.mouse.move(title2.x + 40, title2.y + title2.height / 2)
    await page.mouse.down()
    await page.mouse.move(title2.x + 52, title2.y + title2.height / 2, { steps: 4 })
    await page.waitForTimeout(150)
    for (const [target, side] of [
      ["term_2", null],
      ["term_1", "down"],
    ]) {
      const at = await within(pane(target), 0.5, 0.9)()
      await page.mouse.move(at.x, at.y, { steps: 10 })
      await page.mouse.move(at.x + 1, at.y)
      await page.waitForTimeout(200)
      const marked = await page
        .locator("[data-drop-side]")
        .evaluateAll((list) => list.map((one) => one.dataset.dropSide))
      expect(JSON.stringify(marked) === JSON.stringify(side ? [side] : []), { target, marked })
    }
    if (out) await page.screenshot({ path: `${out}/light-1440-drop.png` })
    // Back onto itself, where letting go changes nothing.
    const own = await within(pane("term_2"), 0.5, 0.5)()
    await page.mouse.move(own.x, own.y, { steps: 10 })
    await page.mouse.up()
    await settle(page)
    expect((await page.locator("[data-drop-zones]").count()) === 0, "the drop places stayed")
    expect(JSON.stringify(await beside()) === '["term_2","term_1"]', await panes(page))
  })
  await step("a pane dragged to the strip has its own tab", async () => {
    await carry(page, title("term_2"), [within(strip, 0.8, 0.5)])
    await ready(page, 1)
    expect((await tabs.count()) === 2 && (await active(page)).id === "term_2", await order())
    expect(seen.tickets.length === connected, seen.tickets)
  })
  await step("held over another tab's chip, that tab opens and takes the drop", async () => {
    await carry(page, tabs.nth(1), [within(tabs.nth(0), 0.5, 0.5), 900], [within(pane("term_1"), 0.5, 0.9)])
    await ready(page, 2)
    expect((await tabs.count()) === 1 && JSON.stringify(await under()) === '["term_1","term_2"]', await panes(page))
    expect(seen.tickets.length === connected, seen.tickets)
  })
  await step("the menus move a pane to a new tab and a tab into a split", async () => {
    await menuOf(tabs.nth(0), "Move pane to new tab")
    await ready(page, 1)
    expect((await tabs.count()) === 2, await order())
    await tabs.nth(0).click({ button: "right" })
    await page.getByRole("menuitem", { name: "Move into split" }).click()
    await page.getByRole("menuitem", { name: "Right", exact: true }).waitFor()
    if (out) await page.screenshot({ path: `${out}/light-1440-move-menu.png` })
    await page.keyboard.press("Escape")
    await page.keyboard.press("Escape")
    await page.getByRole("menuitem").first().waitFor({ state: "detached" })
    await menuOf(tabs.nth(0), "Move into split", "Right")
    await ready(page, 2)
    expect((await tabs.count()) === 1, await order())
    await beside()
    await title("term_1").click({ button: "right" })
    await page.getByRole("menuitem", { name: "Move pane to new tab" }).click()
    await ready(page, 1)
    expect((await tabs.count()) === 2 && seen.tickets.length === connected, await order())
  })
  await step("a pane's menu splits that pane on another machine, also one without the keyboard", async () => {
    await page.keyboard.press("Control+Shift+O")
    await ready(page, 2)
    expect((await active(page)).id !== "term_1", await panes(page))
    const asked = page.waitForRequest(
      (request) => request.method() === "POST" && request.url().includes("/machines/m2/terminal-sessions"),
    )
    await title("term_1").click({ button: "right" })
    await page.getByRole("menuitem", { name: "Split down" }).click()
    await page.getByRole("menuitem", { name: /^macbook/ }).waitFor()
    if (out) await page.screenshot({ path: `${out}/light-1440-pane-menu.png` })
    await page.getByRole("menuitem", { name: /^macbook/ }).click()
    await asked
    await ready(page, 3)
    const all = await panes(page)
    const old = all.find((one) => one.id === "term_1")
    const added = all.find((one) => one.active)
    expect(Math.abs(added.x - old.x) <= 2 && added.y >= old.y + old.height, all)
  })
  await step("the tab's menu splits down on a chosen machine", async () => {
    const asked = page.waitForRequest(
      (request) => request.method() === "POST" && request.url().includes("/machines/m1/terminal-sessions"),
    )
    await page.getByRole("tab", { selected: true }).click({ button: "right" })
    await page.getByRole("menuitem", { name: "Split down" }).click()
    await page.getByRole("menuitem", { name: "On this machine" }).waitFor()
    if (out) await page.screenshot({ path: `${out}/light-1440-split-menu.png` })
    // The pane with the keyboard is on macbook now, so the others are listed.
    await page.getByRole("menuitem", { name: /^homelab/ }).click()
    await asked
    await ready(page, 4)
  })
  expect(seen.errors.length === 0, seen.errors)
  await context.close()
}

async function blocked() {
  const { context, page, seen } = await open({ viewport: { width: 1280, height: 800 } }, { blocked: true })
  await steps("blocked-storage", page)("the page works and splits without storage", async () => {
    await page.goto(`${origin}/terminals/term_1`)
    await ready(page, 1)
    await page.keyboard.press("Control+Shift+O")
    await ready(page, 2)
    await page.reload()
    await ready(page, 1)
    expect(seen.errors.length === 0, seen.errors)
  })
  await context.close()
}

/** Opens the menu of the shown tab, as a long press does. */
async function tabMenu(page) {
  await page
    .getByRole("tab", { selected: true })
    .dispatchEvent("contextmenu", { bubbles: true, clientX: 60, clientY: 70 })
  await page.getByRole("menuitem").first().waitFor()
}

/** A click in the empty part of a pane's terminal. */
const clickPane = async (page, id) => {
  await page.locator(`${shown} [data-pane="${id}"] .terminal-host`).click({ position: { x: 300, y: 300 } })
  await settle(page)
}
/** What the terminals get for one press. */
const press = async (page, keys) => {
  const from = await mark(page)
  await page.keyboard.press(keys)
  await settle(page)
  return JSON.stringify(await typed(page, from))
}
const only = (id, text) => JSON.stringify({ [id]: text })
const clipboard = (page) => page.evaluate(() => navigator.clipboard.readText())
const setClipboard = (page, text) => page.evaluate((text) => navigator.clipboard.writeText(text), text)
const selected = (page) => page.evaluate(() => window.getSelection().toString())

/** The ways to select with the mouse in a pane, and what each selects. Its first row says "ready <terminal>". */
function gestures(page, id) {
  const host = page.locator(`${shown} [data-pane="${id}"] .terminal-host`)
  const row = host.locator(".term-row", { hasText: `ready ${id}` })
  const dragTo = async (end) => {
    const box = await row.boundingBox()
    await page.mouse.move(box.x + 1, box.y + box.height / 2)
    await page.mouse.down()
    const to = await end(box)
    await page.mouse.move(to.x, to.y, { steps: 10 })
    await page.mouse.up()
  }
  // Let go under the terminal, where no click reaches it.
  const below = async () => {
    const box = await host.boundingBox()
    return { x: box.x + 90, y: box.y + box.height + 2 }
  }
  return [
    ["a drag", /^ready/, () => dragTo((box) => ({ x: box.x + 90, y: box.y + box.height / 2 }))],
    ["a double-click", /^ready$/, () => row.dblclick({ position: { x: 20, y: 5 } })],
    ["a triple-click", new RegExp(`^ready ${id}\\s*$`), () => row.click({ clickCount: 3, position: { x: 20, y: 5 } })],
    ["a drag let go below the terminal", /^ready/, () => dragTo(below)],
  ]
}

/**
 * Each way of selecting keeps the text and the keyboard, can be copied, and typing afterwards reaches the shell. In a
 * split, `from` is the other pane: every gesture starts in the pane without the keyboard.
 */
async function selections(page, step, { where, id, from, mac }) {
  for (const [how, text, select] of gestures(page, id)) {
    const choose = async () => {
      if (from) await clickPane(page, from)
      await select()
      await settle(page)
      const now = await page.evaluate(() => ({
        text: window.getSelection().toString(),
        keys:
          document.activeElement.tagName === "TEXTAREA" && document.activeElement.closest("[data-pane]").dataset.pane,
      }))
      expect(text.test(now.text) && now.keys === id && (await active(page)).id === id, now)
    }
    await step(`${where}: ${how} keeps the text and the keyboard; copy, then type`, async () => {
      await setClipboard(page, "")
      await choose()
      if (mac) {
        // Cmd+C is the browser's own and leaves the selection; its copy is asked for here as its menu does.
        expect((await press(page, "Meta+c")) === "{}" && text.test(await selected(page)), "Cmd+C did not leave it")
        await page.evaluate(() => document.execCommand("copy"))
      } else expect((await press(page, "Control+c")) === "{}", "Ctrl+C reached the shell with text selected")
      expect(text.test(await clipboard(page)), `copied ${JSON.stringify(await clipboard(page))}`)
      // Then Ctrl+C is the shell's: after one copy, and on a Mac with the text still selected.
      const next = await press(page, "Control+c")
      expect(next === only(id, "\x03") && (await selected(page)) === "", { next, left: await selected(page) })
      await choose()
      const got = await press(page, "x")
      expect(got === only(id, "x") && (await selected(page)) === "", { got, left: await selected(page) })
    })
  }
}

/** Ctrl+C is the shell's, unless text is selected in the terminal itself; on a Mac, always. */
async function interrupts() {
  for (const mac of [false, true]) {
    const { context, page, seen } = await open({ viewport: { width: 1440, height: 900 } })
    await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin })
    if (mac) await context.addInitScript(() => Object.defineProperty(navigator, "platform", { get: () => "MacIntel" }))
    const step = steps(mac ? "ctrl-c-mac" : "ctrl-c", page)
    await page.goto(`${origin}/terminals/term_1`)
    await ready(page, 1)
    await selections(page, step, { where: "one pane", id: "term_1", mac })
    await page.keyboard.press(mac ? "Meta+d" : "Control+Shift+O")
    await ready(page, 2)
    const [left, right] = await panes(page)
    await selections(page, step, { where: "split", id: left.id, from: right.id, mac })
    await step("with text selected, Enter and a paste reach the shell", async () => {
      const [, , doubleClick] = gestures(page, left.id)[1]
      await setClipboard(page, "pasted")
      for (const [keys, sent] of [
        ["Enter", "\r"],
        // Ctrl+V pastes, except on a Mac, where it is the shell's.
        ["Control+v", mac ? "\x16" : "pasted"],
      ]) {
        await doubleClick()
        await settle(page)
        const got = await press(page, keys)
        expect(got === only(left.id, sent) && (await selected(page)) === "", { keys, got })
      }
    })
    if (!mac) await interruptsLinux(page, step, left, right)
    expect(seen.errors.length === 0, seen.errors)
    await context.close()
  }
}

/** What only Linux and Windows have to get right, in a split: other selections, Ctrl+Shift+C, a flood. */
async function interruptsLinux(page, step, left, right) {
  await step("text selected elsewhere on the page or in the other pane does not take Ctrl+C", async () => {
    await clickPane(page, left.id)
    for (const where of ["header", `${shown} [data-pane="${right.id}"] .terminal-host`]) {
      const before = await page.evaluate((where) => {
        document.querySelector("[data-pane-active] textarea").focus()
        window.getSelection().selectAllChildren(document.querySelector(where))
        return { text: window.getSelection().toString(), keys: document.activeElement.tagName }
      }, where)
      expect(before.text && before.keys === "TEXTAREA", { where, before })
      const got = await press(page, "Control+c")
      expect(got === only(left.id, "\x03"), { where, got })
      await page.evaluate(() => window.getSelection().removeAllRanges())
    }
  })
  await step("Ctrl+Shift+C copies and never reaches the shell", async () => {
    await clickPane(page, left.id)
    expect((await press(page, "Control+Shift+C")) === "{}", "sent with nothing selected")
    await setClipboard(page, "")
    await page
      .locator(`${shown} [data-pane="${left.id}"] .term-row`, { hasText: `ready ${left.id}` })
      .dblclick({ position: { x: 20, y: 5 } })
    await settle(page)
    expect((await press(page, "Control+Shift+C")) === "{}", "sent with a word selected")
    expect((await clipboard(page)) === "ready", `copied ${JSON.stringify(await clipboard(page))}`)
  })
  await step("with both panes flooded, Ctrl+C reaches the pane with the keyboard and no other", async () => {
    await clickPane(page, left.id)
    await page.evaluate(
      (terminals) => {
        const channel = new BroadcastChannel("stub-program")
        window.flood = setInterval(() => {
          for (const terminal of terminals)
            channel.postMessage({ terminal, text: `\x1b[H${Math.random().toString(36).repeat(20)}\r\n` })
        }, 5)
      },
      [left.id, right.id],
    )
    try {
      for (const id of [left.id, right.id, left.id]) {
        await clickPane(page, id)
        expect((await active(page)).id === id, await panes(page))
        const got = await press(page, "Control+c")
        expect(got === only(id, "\x03"), { id, got })
      }
    } finally {
      await page.evaluate(() => clearInterval(window.flood))
    }
  })
  await step("a press on a pane's line keeps the keyboard, and no title is selectable", async () => {
    await clickPane(page, left.id)
    const line = page.locator(`${shown} [data-pane="${left.id}"] [draggable="true"]`)
    await line.click({ position: { x: 20, y: 10 } })
    await settle(page)
    const got = await press(page, "Control+c")
    expect(got === only(left.id, "\x03"), { got })
    for (const title of [line, page.getByRole("tab").locator("..")])
      expect((await title.evaluate((one) => getComputedStyle(one).userSelect)) === "none", "a title can be selected")
  })
}

/** A window with panes made as narrow as a phone, and wide again. */
async function resized() {
  const wide = { width: 1280, height: 800 }
  const small = { width: 390, height: 844 }
  const { context, page, seen } = await open({ viewport: wide })
  const step = steps("resized", page)
  const tabs = page.getByRole("tab")
  const lines = page.getByRole("button", { name: /^Close .* pane$/ })
  const inUse = async () => (await panes(page)).filter((pane) => pane.visible)
  let before
  await step("a narrow window shows the pane in use only, whole and without its line", async () => {
    await page.goto(`${origin}/terminals/term_1`)
    await ready(page, 1)
    await page.keyboard.press("Control+Shift+O")
    await ready(page, 2)
    await drag(page, handle(page, "vertical"), 120)
    before = await panes(page)
    expect((await lines.count()) === 2, "each pane has its line")
    await page.setViewportSize(small)
    await ready(page, 2)
    const seenNow = await inUse()
    expect(seenNow.length === 1 && seenNow[0].active && seenNow[0].width >= 389, seenNow)
    expect((await lines.count()) === 0, "a pane still has its line")
    expect((await page.getByRole("button", { name: /^(Split|Zoom)/ }).count()) === 0, "the bar still has pane buttons")
  })
  await step("there each pane is a tab of its own, and the split comes back as it was", async () => {
    expect((await tabs.count()) === 2, `${await tabs.count()} tabs`)
    expect((await page.locator('[role="tablist"] [draggable="true"]').count()) === 0, "a tab can be dragged")
    for (const at of [0, 1]) {
      await tabs.nth(at).click()
      await settle(page)
      const seenNow = await inUse()
      expect(seenNow.length === 1 && seenNow[0].id === before[at].id && seenNow[0].width >= 389, { at, seenNow })
      expect((await tabs.nth(at).getAttribute("aria-selected")) === "true", "the tab is not selected")
      expect(new URL(page.url()).pathname === `/terminals/${before[at].id}`, page.url())
      const from = await mark(page)
      await page.keyboard.type("n")
      await settle(page)
      expect(JSON.stringify(await typed(page, from)) === JSON.stringify({ [before[at].id]: "n" }), at)
    }
    if (out) await page.screenshot({ path: `${out}/light-390-split-tabs.png` })
    await page.setViewportSize(wide)
    await ready(page, 2)
    expect((await tabs.count()) === 1 && same(before, await panes(page)), { before, now: await panes(page) })
    expect(seen.tickets.length === 2 && seen.starts.length === 1, seen)
  })
  await step("a tab closed on a narrow window closes only its pane", async () => {
    await page.setViewportSize(small)
    await ready(page, 2)
    await tabs
      .nth(1)
      .locator("..")
      .getByRole("button", { name: /^Close .* tab$/ })
      .click()
    await ready(page, 1)
    expect((await tabs.count()) === 1 && (await active(page)).id === before[0].id, await panes(page))
    await page.setViewportSize(wide)
    await ready(page, 1)
    expect((await lines.count()) === 0 && seen.closes.length === 0 && seen.tickets.length === 2, seen)
    expect(seen.errors.length === 0, seen.errors)
  })
  await context.close()
}

const phone = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 2, hasTouch: true, isMobile: true }

async function narrow() {
  const { context, page, seen } = await open(phone)
  const step = steps("narrow", page)
  await page.goto(`${origin}/terminals/term_1`)
  await page.waitForFunction(() =>
    document.querySelector(".terminal-host")?.paperboatTerminalText?.().includes("ready"),
  )
  await step("the bar has the way back, the title, Share and More, and More names the rest", async () => {
    const bar = page.locator("header")
    const controls = await bar
      .locator("a, button")
      .evaluateAll((all) =>
        all
          .filter((one) => one.checkVisibility())
          .map((one) => one.getAttribute("aria-label") ?? one.textContent.trim()),
      )
    expect(JSON.stringify(controls) === '["Terminals","Share","More"]', controls)
    await bar.getByText("api server").waitFor()
    await page.getByRole("button", { name: "More" }).click()
    await page.getByRole("menuitem").first().waitFor()
    const entries = await page.getByRole("menuitem").allInnerTexts()
    expect(
      JSON.stringify(entries) === '["Start recording","Search","Upload files","Theme","People (0)","Close terminal"]',
      entries,
    )
    if (out) await page.screenshot({ path: `${out}/light-390-more.png` })
    await page.getByRole("menuitem", { name: "Search" }).click()
    await page.waitForFunction(() => document.activeElement?.getAttribute("aria-label") === "Search terminal")
    await page.keyboard.press("Escape")
  })
  await step("Theme in More opens the themes inside the screen", async () => {
    await page.getByRole("button", { name: "More" }).click()
    await page.getByRole("menuitem", { name: "Theme" }).click()
    const automatic = page.getByRole("menuitemradio", { name: "Automatic" })
    await automatic.waitFor()
    await settle(page)
    const { x, width } = await automatic.boundingBox()
    expect(x >= 0 && x + width <= 390, { x, width })
    if (out) await page.screenshot({ path: `${out}/light-390-more-theme.png` })
    await automatic.click()
    while (await page.getByRole("menu").count()) {
      await page.keyboard.press("Escape")
      await page.waitForTimeout(200)
    }
  })
  await step("the extra keys are the last thing on the page, and the keyboard does not cover them", async () => {
    const keys = page.getByRole("group", { name: "Extra keys" })
    const bottom = async () => (({ y, height }) => y + height)(await keys.boundingBox())
    expect(Math.abs((await bottom()) - 844) < 1, await bottom())
    const size = await page.locator(".terminal-host").boundingBox()
    const keyboard = (height) =>
      page.evaluate((height) => {
        Object.defineProperty(visualViewport, "height", { value: height, configurable: true })
        visualViewport.dispatchEvent(new Event("resize"))
      }, height)
    await keyboard(500)
    expect(Math.abs((await bottom()) - 500) < 1, await bottom())
    expect((await page.locator(".terminal-host").boundingBox()).height === size.height, "the terminal changed its size")
    await keyboard(844)
    expect(Math.abs((await bottom()) - 844) < 1, await bottom())
  })
  await step("a phone has no panes: neither the tab's menu nor a shortcut splits", async () => {
    await tabMenu(page)
    const entries = await page.getByRole("menuitem").allInnerTexts()
    expect(JSON.stringify(entries) === '["New terminal on homelab","Close tab","Close other tabs"]', entries)
    expect(
      (await page.locator('[data-slot="context-menu-separator"]').count()) === 1,
      "one line between the two groups",
    )
    await page.keyboard.press("Escape")
    await page.getByRole("menuitem").first().waitFor({ state: "detached" })
    await page.locator(".terminal-host textarea").focus()
    await page.keyboard.press("Control+Shift+O")
    await settle(page)
    expect((await panes(page)).length === 1 && seen.starts.length === 0, seen.starts)
    expect((await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)) <= 0, "wider than the page")
  })
  expect(seen.errors.length === 0, seen.errors)
  await context.close()
}

async function pictures() {
  if (!out) return
  for (const colorScheme of ["light", "dark"])
    for (const [width, options] of [
      [1440, { viewport: { width: 1440, height: 900 } }],
      [390, phone],
    ]) {
      const { context, page } = await open({ ...options, colorScheme })
      // With the pointer out of the way, so no tooltip stays in the picture.
      const shot = async (what) => {
        if (width === 1440 && what !== "tooltip") await page.mouse.move(640, 600)
        await settle(page)
        await page.screenshot({ path: `${out}/${colorScheme}-${width}-${what}.png` })
      }
      const split = async (keys, count) => {
        await page.keyboard.press(keys)
        await page.waitForFunction(
          ([shown, count]) =>
            [...document.querySelectorAll(`${shown} [data-pane]`)].filter((pane) =>
              pane.querySelector(".terminal-host")?.paperboatTerminalText?.().includes("ready"),
            ).length === count,
          [shown, count],
        )
        await settle(page)
      }
      await page.goto(`${origin}/terminals/term_1`)
      await page.waitForFunction(() =>
        document.querySelector(".terminal-host")?.paperboatTerminalText?.().includes("ready"),
      )
      await shot("one")
      if (width === 390) {
        await tabMenu(page)
        await shot("menu")
        await context.close()
        continue
      }
      await split("Control+Shift+O", 2)
      await program(page, (await active(page)).id, "\x1b]2;Fix the retry test\x07")
      await shot("two")
      await split("Control+Shift+E", 3)
      await shot("three")
      await page.keyboard.press("Control+Shift+Enter")
      await settle(page)
      await shot("big")
      await page.keyboard.press("Control+Shift+Enter")
      await page.getByRole("button", { name: "Zoom pane", exact: true }).hover()
      await settle(page)
      await shot("tooltip")
      await context.close()
    }
}

for (const run of [desktop, dragging, blocked, interrupts, resized, narrow, pictures]) {
  try {
    await run()
  } catch (error) {
    failed++
    console.log(`FAIL  ${run.name}  (${error.message.split("\n")[0]})`)
  }
}
await browser.close()
process.exit(failed ? 1 : 0)
