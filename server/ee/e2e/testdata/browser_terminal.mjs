// The browser of TestE2EBrowserTerminal, which sets the E2E_ variables; PW_MODULE and PW_CHROMIUM as for the console's checks.
import { execFileSync } from "node:child_process"
import { readFile } from "node:fs/promises"
import { join } from "node:path"

const env = process.env
const { chromium } = await import(env.PW_MODULE)
const browser = await chromium.launch({
  executablePath: env.PW_CHROMIUM,
  args: [
    `--host-resolver-rules=MAP ${env.E2E_SERVER_HOST} 127.0.0.1, MAP *.example.test ${env.E2E_NODE}`,
    "--ignore-certificate-errors", // the test's own CAs; the terminal inside is checked against the machine's key
    "--disable-features=LocalNetworkAccessChecks", // the test's node has a private address
  ],
})
try {
  const context = await browser.newContext({ ignoreHTTPSErrors: true })
  const cookie = (name, value) => ({ name, value, url: env.E2E_ORIGIN, secure: true })
  await context.addCookies([cookie(env.E2E_SESSION_COOKIE, env.E2E_SESSION), cookie(env.E2E_CSRF_COOKIE, env.E2E_CSRF)])
  // The server's own origin, as the console has it in production; only the page and the terminal's files come from here.
  await context.route(`${env.E2E_ORIGIN}/`, (route) => route.fulfill({ contentType: "text/html", body: "<!doctype html>" }))
  await context.route(`${env.E2E_ORIGIN}/terminal/**`, async (route) => {
    const name = new URL(route.request().url()).pathname.split("/").pop()
    const contentType = name.endsWith(".wasm") ? "application/wasm" : "text/javascript"
    await route.fulfill({ contentType, body: await readFile(join(env.E2E_FILES, name)) })
  })
  const page = await context.newPage()
  page.on("console", (message) => console.log("page:", message.text()))
  page.on("pageerror", (error) => console.log("page error:", error.message))
  await page.goto(`${env.E2E_ORIGIN}/`)

  await page.evaluate(() => {
    const worker = new Worker("/terminal/browser-terminal-worker.js", { type: "module" })
    const waiting = new Map()
    let calls = 0
    const call = (method, args, callbackID) =>
      new Promise((resolve, reject) => {
        waiting.set(++calls, { resolve, reject, method })
        worker.postMessage({ type: "call", id: calls, method, args, callbackID })
      })
    const now = (window.terminal = { screen: "", next: "0", attached: null, states: [], fatal: "" })
    worker.onerror = (event) => (now.fatal = `worker: ${event.message}`)
    worker.onmessage = ({ data }) => {
      if (data.type === "fatal") now.fatal = data.reason || "the worker ended"
      if (data.type === "result") {
        const { resolve, reject, method } = waiting.get(data.id)
        waiting.delete(data.id)
        if (data.error || data.value?.error) reject(new Error(`${method}: ${data.value?.error ?? "failed"} ${data.value?.message ?? ""}`))
        else resolve(data.value)
      }
      if (data.type !== "events") return
      for (const event of data.batch.events) {
        if (event.type === "state") now.states.push(`${event.state} ${event.code ?? ""}`.trim())
        if (event.type === "attached") {
          now.attached = { resumed: event.resumed, gap: event.gap }
          now.screen += new TextDecoder().decode(event.screen)
          now.next = event.screen_sequence
        }
        if (event.type === "output") {
          now.screen += new TextDecoder().decode(event.data)
          now.next = event.next_sequence
        }
      }
      worker.postMessage({ type: "consumed", callbackID: data.callbackID, id: data.batch.id })
    }
    let connections = 0
    let id = ""
    now.type = (line) => call("sendInput", [id, new TextEncoder().encode(line + "\n")])
    now.open = async (path, headers) => {
      if (id) worker.postMessage({ type: "leave", id, callbackID: connections })
      Object.assign(now, { screen: "", attached: null, states: [] })
      const key = await call("createIdentity", [])
      const response = await fetch(path, {
        method: "POST",
        headers: { ...headers, "Content-Type": "application/json", "Idempotency-Key": crypto.randomUUID() },
        body: JSON.stringify({ browser_public_key_sha256: key.public_key_sha256 }),
      })
      const answer = await response.json()
      if (!response.ok) return `ticket: ${response.status} ${JSON.stringify(answer)}`
      const ticket = answer.data
      const started = await call(
        "connect",
        [
          key.id,
          {
            url: ticket.stream_url,
            subprotocols: ticket.subprotocols,
            owner_account_id: ticket.owner_account_id,
            machine_id: ticket.machine_id,
            root_key_id: ticket.root_key_id,
            root_public_key: ticket.root_public_key,
            root_fingerprint: ticket.root_fingerprint,
            terminal_session_id: path.split("/")[3],
            role: ticket.role,
            from_sequence: now.next,
            at_live_boundary: now.next === "0",
          },
        ],
        ++connections,
      )
      id = started.id
      return ""
    }
  })

  const until = async (what, ready, seconds = 30) => {
    const deadline = Date.now() + seconds * 1000
    for (;;) {
      const now = await page.evaluate(() => JSON.parse(JSON.stringify(window.terminal)))
      if (now.fatal) throw new Error(`${what}: ${now.fatal}`)
      if (ready(now)) return now
      if (Date.now() > deadline) throw new Error(`${what}: not within ${seconds} s: ${JSON.stringify({ ...now, screen: now.screen.slice(-600) })}`)
      await page.waitForTimeout(200)
    }
  }
  // As the console does, a try that did not attach is made again with a new key and ticket.
  const open = async () => {
    let last
    for (const deadline = Date.now() + 90_000; Date.now() < deadline; await page.waitForTimeout(2000)) {
      const csrf = (await context.cookies(env.E2E_ORIGIN)).find(({ name }) => name === env.E2E_CSRF_COOKIE).value
      const path = `/v1/terminal-sessions/${env.E2E_TERMINAL}/browser-ticket?workspace=personal`
      last = await page.evaluate(([path, headers]) => window.terminal.open(path, headers), [path, { [env.E2E_CSRF_HEADER]: csrf }])
      if (!last) {
        try {
          return (await until("attach", (now) => now.attached)).attached
        } catch (error) {
          last = error.message
        }
      }
      console.log("open:", last)
    }
    throw new Error(`the terminal did not open: ${last}`)
  }
  const type = (line) => page.evaluate((line) => window.terminal.type(line), line)
  const shows = (text) => until(`the terminal shows ${text}`, (now) => now.screen.includes(text))

  await open()
  // What is typed is echoed, so every expected answer is one only the shell can make.
  await type("kept=$((40+2)); echo first-$kept")
  await shows("first-42")
  await type("(sleep 5; echo away-$((40+3))) &")
  await until("the command line is taken", (now) => now.screen.includes("sleep 5"))

  const before = Date.now()
  execFileSync("sudo", ["ss", "-K", "-t", "state", "established", "dst", env.E2E_NODE, "dport", "=", ":443"])
  const lost = await until("the connection is lost", (now) => now.states.some((state) => /^(reconnecting|transport-error|closed)/.test(state)), 20)
  console.log("lost:", lost.states.join(", "))
  if (lost.screen.includes("away-43")) throw new Error("the background line came before the connection was lost")
  await page.waitForTimeout(Math.max(0, before + 7000 - Date.now())) // the line is printed while nobody is connected

  const back = await open()
  console.log("back:", JSON.stringify(back))
  if (!back.resumed || back.gap) throw new Error(`the terminal was not resumed where it was left: ${JSON.stringify(back)}`)
  await shows("away-43")
  await type("echo same-$kept-$((40+4))")
  await shows("same-42-44")
  console.log("same terminal, nothing missing")
} finally {
  await browser.close()
}
