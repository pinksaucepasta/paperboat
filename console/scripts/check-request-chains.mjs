// What every main page costs before it can be used and while it stays open, for a first visit, a reload with a warm cache
// and a client navigation back. A round trip to the console is about 0.2 s from India, so every request that waits for
// another is felt, and every read is load on the control plane. Against scripts/pages-stub.mjs and machine-stub.mjs.
//   next build && PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-request-chains.mjs
//   ORIGIN=<running console>   measure it instead of starting `next start`; it must be a production build whose
//                              PAPERBOAT_SERVER_URL is http://127.0.0.1:$STUB_PORT (default 4171)
//   CHAINS=1                   print every chain, not only those of failing rows
//   IDLE=0                     skip the second table (open 60 s, refocus, reconnect; about 3 minutes, all pages at once)
// Every browser request goes through a local HTTP/2 proxy (needs openssl for its certificate) that holds it 200 ms; the
// HTTP cache works as usual, and HTTP/2 keeps the browser's six-connections queue out of the count.
// "In a row" is the longest chain of requests each starting after the one before ended, until the page is usable. A
// streamed page (document, RSC) counts as ended at its first byte; router prefetches, fonts, pictures and the held
// presence request are left out (nothing waits for them). "Server" is the same for control-plane reads while rendering, each held 20 ms.
// "Reads" is everything that reached the control plane, the browser's through the console's relay plus the render's,
// until usable and 5 s after; a path read more than once is named under the row.
// The stand-in terminal worker loads what the real one loads (output-flow.js, wasm_exec.js and browserterminal.wasm together), empty: sizes and
// compile time are not measured, nor is the WebSocket to the machine. Exits 1 when a row needs more than agreed.
import { createServer, request as httpRequest } from "node:http"
import { createSecureServer } from "node:http2"
import { spawn, execFileSync } from "node:child_process"
import { createHash, X509Certificate } from "node:crypto"
import { existsSync, mkdtempSync, readFileSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { fileURLToPath } from "node:url"
import { server as pages } from "./pages-stub.mjs"
import { machineTicket, stubMachines } from "./machine-stub.mjs"

/** Agreed [in a row, server in a row, reads]: lower them as they are fixed, never raise them to pass. */
const agreed = {
  "Machines /": { first: [3, 1, 18], reload: [1, 1, 18], click: [0, 0, 8] },
  "Machine /machines/m1": { first: [2, 2, 15], reload: [2, 2, 15], click: [0, 0, 6] },
  "Terminal /terminals/term_1": { first: [5, 1, 8], reload: [2, 1, 8], click: [2, 1, 9] }, // a click opens a tab: the one left behind may ask once more
  "Files /files": { first: [2, 1, 12], reload: [1, 1, 12], click: [0, 0, 3] },
  "Inbox /files?machine=m1": { first: [5, 1, 14], reload: [2, 1, 14], click: [1, 0, 3] },
  "Tunnels /tunnels": { first: [3, 1, 10], reload: [1, 1, 10], click: [0, 0, 1] },
  "Usage /usage": { first: [3, 1, 9], reload: [2, 1, 9], click: [0, 0, 1] },
  "Access /access": { first: [3, 1, 9], reload: [1, 1, 9], click: [0, 0, 1] },
  "Environment /environment": { first: [2, 1, 9], reload: [1, 1, 9], click: [0, 0, 1] },
}
/** Agreed reads [while open 60 s, on focus after 60 s away, on reconnect]; a timer can fall either side, so 2 over passes. */
const agreedIdle = {
  "Machines /": [9, 12, 10],
  "Machine /machines/m1": [6, 10, 6],
  "Terminal /terminals/term_1": [4, 3, 3],
  "Files /files": [7, 7, 5],
  "Inbox /files?machine=m1": [7, 9, 6],
  "Tunnels /tunnels": [7, 6, 5],
  "Usage /usage": [3, 4, 3],
  "Access /access": [3, 5, 4],
  "Environment /environment": [3, 5, 4],
}

// `ready` is something real the page is for; `via` are the clicks that lead back to it, the last of which is timed.
const pagesToCheck = [
  {
    name: "Machines /",
    path: "/",
    ready: (p) => p.locator("#machines-table tbody").getByText("homelab"),
    via: ["/usage", "/"],
  },
  {
    name: "Machine /machines/m1",
    path: "/machines/m1",
    ready: (p) => p.locator("main dl").getByText("127.100.1.1"),
    via: ["/", "/machines/m1"],
  },
  {
    name: "Terminal /terminals/term_1",
    path: "/terminals/term_1",
    opensTab: true,
    ready: (p) => p.locator('[data-terminal-phase="attached"]'),
    via: ["/", "/terminals", "/terminals/term_1"],
  },
  {
    name: "Files /files",
    path: "/files",
    ready: (p) => p.locator('main a[href="/files?machine=m1"]'),
    via: ["/usage", "/files"],
  },
  {
    name: "Inbox /files?machine=m1",
    path: "/files?machine=m1",
    ready: (p) => p.locator("main").getByText("report.pdf"),
    via: ["/files", "/files?machine=m1"],
  },
  {
    name: "Tunnels /tunnels",
    path: "/tunnels",
    ready: (p) => p.locator("main").getByText("home-assistant"),
    via: ["/access", "/tunnels"],
  },
  {
    name: "Usage /usage",
    path: "/usage",
    ready: (p) => p.locator("main table tbody tr").getByText("homelab"),
    via: ["/tunnels", "/usage"],
  },
  {
    name: "Access /access",
    path: "/access",
    ready: (p) => p.locator("main").getByText("group:platform"),
    via: ["/usage", "/access"],
  },
  {
    name: "Environment /environment",
    path: "/environment",
    ready: (p) => p.locator('input[name="vault-password"]'),
    via: ["/usage", "/environment"],
  },
]

const roundTripMs = 200
const controlMs = 20
const now = () => performance.now()
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms))
/** "GET /v1/x" without what differs from one read to the next (a time range's ends). */
const read = (one) =>
  `${one.method} ${one.path
    .replace(/^\/api/, "")
    .replace(/([?&])(start|end)=[^&]*&?/g, "$1")
    .replace(/[?&]$/, "")}`
/** "name ×n" for every read in `entries`, the repeated ones only unless `all`. */
function tally(entries, all = false) {
  const counts = new Map()
  for (const one of entries) counts.set(read(one), [...(counts.get(read(one)) ?? []), one.side])
  return [...counts]
    .filter(([, sides]) => all || sides.length > 1)
    .sort((a, b) => b[1].length - a[1].length)
    .map(([name, sides]) => `${name}${sides.length > 1 ? ` ×${sides.length}` : ""} (${[...new Set(sides)].join("+")})`)
}
const listen = (server, port = 0) =>
  new Promise((resolve) => server.listen(port, "127.0.0.1", () => resolve(server.address().port)))
let browserLog = []
let serverLog = []

// The control plane: the pages stub, late, plus the terminal's ticket it lacks.
const control = createServer((request, response) => {
  const path = request.url.split("?")[0]
  // The browser's own calls come through the console's relay (which names a support reference), not from a render.
  const side = request.headers["support-reference"] ? "browser" : "server"
  const probe = request.headers.cookie?.match(/pb-probe=(\d+)/)?.[1]
  const entry = { method: request.method, path: request.url, start: now(), side, probe }
  if (path !== "/v1/auth/csrf") serverLog.push(entry)
  response.on("finish", () => (entry.done = entry.end = now()))
  // Live presence: nothing changes, so the wait ends by itself.
  if (path === "/v1/machines/events") {
    const answer = () =>
      response.writeHead(200, { "content-type": "application/json" }).end(JSON.stringify({ data: { generation: "1" } }))
    const wait = setTimeout(answer, request.url.includes("generation=1") ? 25_000 : controlMs)
    return response.on("close", () => clearTimeout(wait))
  }
  setTimeout(() => {
    if (!/^\/v1\/terminal-sessions\/[^/]+\/browser-ticket$/.test(path)) return pages.emit("request", request, response)
    response.writeHead(200, { "content-type": "application/json" })
    response.end(JSON.stringify({ data: { ...machineTicket("m1"), role: "owner" } }))
  }, controlMs)
})

// The encryption worker: machine-stub's answers, plus a terminal that attaches, after the loads of the real worker.
let machineWorker
const inbox = {
  m1: [{ id: "0123456789abcdef", name: "report.pdf", size: 1200, received_at: new Date().toISOString() }],
}
await stubMachines({ route: (_, handle) => handle({ fulfill: ({ body }) => (machineWorker = body) }) }, { inbox })
function terminalStandIn() {
  const ready = (async () => {
    const version = self.location.search
    const files = [
      import(`./output-flow.js${version}`),
      import(`./wasm_exec.js${version}`),
      fetch(`./browserterminal.wasm${version}`),
    ]
    await (await Promise.all(files))[2].arrayBuffer()
  })()
  const answer = self.onmessage
  self.onmessage = async (event) => {
    await ready
    const { data } = event
    const config = data.method === "connect" && data.args[1]
    if (!config?.terminal_session_id) return answer(event)
    const connection_id = `terminal_${data.id}`
    self.postMessage({ type: "result", id: data.id, value: { id: connection_id } })
    const attached = {
      type: "attached",
      connection_id,
      screen: new TextEncoder().encode("$ "),
      screen_sequence: "2",
      columns: 80,
      rows: 24,
      role: config.role,
    }
    self.postMessage({ type: "events", callbackID: data.callbackID, batch: { id: 1, events: [attached] } })
  }
}
// What `next start` answers for these files of public/ (two of them are built by `prebuild`).
const standIns = {
  "/terminal/browser-terminal-worker.js": ["text/javascript", `${machineWorker}\n;(${terminalStandIn})()`],
  "/terminal/wasm_exec.js": ["text/javascript", ""],
  "/terminal/browserterminal.wasm": ["application/wasm", ""],
}

let upstream // the console's own origin
let origin // the proxy's, what the browser sees
const hop = /^(:|connection$|keep-alive$|transfer-encoding$|upgrade$|host$)/
function forward(request, response, body, entry) {
  const first = () => (entry.first ??= now())
  const standIn = standIns[request.url.split("?")[0]]
  if (standIn) {
    const headers = {
      "content-type": standIn[0],
      "cache-control": /\?v=[0-9a-f]{16}$/.test(request.url)
        ? "public, max-age=31536000, immutable"
        : "public, max-age=0",
      etag: '"stand-in"',
    }
    const unchanged = request.headers["if-none-match"] === headers.etag
    first()
    response.writeHead(unchanged ? 304 : 200, headers)
    return response.end(unchanged ? undefined : standIn[1])
  }
  const headers = Object.fromEntries(Object.entries(request.headers).filter(([name]) => !hop.test(name)))
  if (headers.origin) headers.origin = upstream
  const onward = httpRequest(upstream + request.url, { method: request.method, headers }, (answer) => {
    const kept = Object.fromEntries(Object.entries(answer.headers).filter(([name]) => !hop.test(name)))
    if (kept.location) kept.location = kept.location.replace(upstream, origin)
    response.writeHead(answer.statusCode, kept)
    answer.once("data", first)
    answer.once("end", first)
    answer.pipe(response)
  })
  onward.on("error", () => response.destroy())
  onward.end(body)
}

const scratch = mkdtempSync(join(tmpdir(), "request-chains-"))
execFileSync(
  "openssl",
  [
    "req",
    "-x509",
    "-newkey",
    "ec",
    "-pkeyopt",
    "ec_paramgen_curve:prime256v1",
    "-nodes",
    "-days",
    "1",
    "-subj",
    "/CN=127.0.0.1",
    "-addext",
    "subjectAltName=IP:127.0.0.1",
    "-keyout",
    join(scratch, "key"),
    "-out",
    join(scratch, "cert"),
  ],
  { stdio: "ignore" },
)
const key = readFileSync(join(scratch, "key"))
const cert = readFileSync(join(scratch, "cert"))
const spki = createHash("sha256")
  .update(new X509Certificate(cert).publicKey.export({ type: "spki", format: "der" }))
  .digest("base64")
const proxy = createSecureServer({ key, cert, allowHTTP1: true }, (request, response) => {
  const headers = request.headers
  const entry = {
    method: request.method,
    path: request.url,
    start: now(),
    streamed: headers["sec-fetch-dest"] === "document" || headers.rsc === "1",
    document: headers["sec-fetch-dest"] === "document",
    // Fonts and pictures: asked on the way, but nothing waits for them before the page works.
    decoration: headers["sec-fetch-dest"] === "image" || headers["sec-fetch-dest"] === "font",
    prefetch: Boolean(headers["next-router-prefetch"] || headers["next-router-segment-prefetch"]),
  }
  browserLog.push(entry)
  const parts = []
  request.on("data", (part) => parts.push(part))
  response.on("close", () => {
    entry.end = now()
    entry.done = entry.streamed ? (entry.first ?? entry.end) : entry.end
  })
  setTimeout(() => forward(request, response, Buffer.concat(parts), entry), roundTripMs)
})

/** The longest chain among the requests that ended by `until`: each starts at or after the one before it ended. */
function longestChain(log, until) {
  const chains = []
  // What an old page still asked before this navigation's document is not part of it.
  const from = log.find((one) => one.document)?.start ?? 0
  const counted = log.filter(
    (one) =>
      !one.prefetch &&
      !one.decoration &&
      !one.path.startsWith("/api/v1/machines/events") &&
      one.start >= from &&
      one.done <= until,
  )
  for (const entry of counted.sort((a, b) => a.start - b.start)) {
    const before = chains.filter((chain) => chain.at(-1).done <= entry.start)
    const best = before.sort((a, b) => b.length - a.length || b.at(-1).done - a.at(-1).done)[0] ?? []
    chains.push([...best, entry])
  }
  return chains.sort((a, b) => b.length - a.length || b.at(-1).done - a.at(-1).done)[0] ?? []
}

/** Until nothing is in flight and nothing new has started for a moment, so the next step finds a filled cache. */
async function settle() {
  const began = now()
  while (now() - began < 15_000) {
    await new Promise((resolve) => setTimeout(resolve, 100))
    if (browserLog.every((one) => one.end && now() - one.end > 800)) return
  }
}

const results = []
let failed = 0
async function measure(page, spec, visit, act, prepare) {
  let error = ""
  const failure = (reason) => (error = reason.message.split("\n")[0])
  await prepare?.().catch(failure)
  browserLog = []
  serverLog = []
  const began = now()
  let usable
  try {
    // A terminal opens in a new tab: the clicks answer the page to watch.
    const watched = (await act())?.watched ?? page
    // Not waitFor: it soon looks only twice a second, and what the page asks for in the background meanwhile would count.
    const target = spec.ready(watched).filter({ visible: true }).first()
    while (!(await target.isVisible().catch(() => false))) {
      if (now() - began > 20_000) throw new Error("not usable after 20 s")
      await sleep(20)
    }
    usable = now()
  } catch (reason) {
    failure(reason)
  }
  const chain = longestChain(browserLog, usable ?? now())
  const rendering = longestChain(
    serverLog.filter((one) => one.side === "server"),
    usable ?? now(),
  )
  await sleep(5000)
  const until = (usable ?? now()) + 5000
  const from = browserLog.find((one) => one.document)?.start ?? began
  const reads = [
    ...browserLog
      .filter((one) => one.path.startsWith("/api/v1/") && one.start >= from && one.start <= until)
      .map((one) => ({ ...one, side: "browser" })),
    ...serverLog.filter((one) => one.side === "server" && one.start <= until),
  ]
  if (process.env.LOG)
    for (const one of browserLog)
      console.log(
        `      log ${spec.name} ${visit}: ${one.method} ${one.path.slice(0, 80)} ${Math.round(one.start - began)}-${Math.round(one.end - began)}${one.prefetch ? " prefetch" : ""}${one.streamed ? " streamed" : ""} usable=${Math.round(usable - began)}`,
      )
  const [browserMost, serverMost, readsMost] = agreed[spec.name][visit]
  const ok = !error && chain.length <= browserMost && rendering.length <= serverMost && reads.length <= readsMost
  if (!ok) failed++
  results.push({ name: spec.name, visit, ok })
  const seconds = usable ? ((usable - began) / 1000).toFixed(2) : "never"
  console.log(
    `${ok ? "PASS" : "FAIL"}  | ${spec.name.padEnd(26)} | ${visit.padEnd(6)} | ${seconds.padStart(5)} s | ${String(chain.length).padStart(2)} browser (≤${browserMost}) | ${rendering.length} server (≤${serverMost}) | ${String(reads.length).padStart(2)} reads (≤${readsMost}): ${reads.filter((one) => one.side === "browser").length} browser + ${reads.filter((one) => one.side === "server").length} render${error && `  ${error}`}`,
  )
  const twice = tally(reads)
  if (twice.length) console.log(`        twice: ${twice.join(", ")}`)
  if (process.env.CHAINS) console.log(`        reads: ${tally(reads, true).join(", ")}`)
  if (!ok || process.env.CHAINS) {
    for (const [side, links] of [
      ["browser", chain],
      ["server", rendering],
    ])
      for (const one of links)
        console.log(
          `        ${side.padEnd(7)} ${one.method} ${one.path.slice(0, 90)}  ${Math.round(one.start - began)}-${Math.round(one.end - began)} ms${one.streamed ? ` (first byte ${Math.round(one.done - began)})` : ""}`,
        )
  }
}

/** The page open and visible for 60 s, then 60 s hidden and focused again, then offline and back. */
async function idle(spec, probe) {
  const context = await newContext({ "pb-probe": String(probe) })
  const page = await context.newPage()
  const mine = (since) => serverLog.filter((one) => one.probe === String(probe) && one.start >= since)
  const visibility = (state) =>
    page.evaluate((state) => {
      Object.defineProperty(document, "visibilityState", { configurable: true, get: () => state })
      Object.defineProperty(document, "hidden", { configurable: true, get: () => state === "hidden" })
      document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
      window.dispatchEvent(new Event(state === "hidden" ? "blur" : "focus"))
    }, state)
  try {
    // Every page is quiet once: the held presence request starts after it, or checks that wait for this would hang.
    await page.goto(origin + spec.path, { waitUntil: "networkidle", timeout: 30_000 })
    await spec.ready(page).filter({ visible: true }).first().waitFor({ timeout: 30_000 })
    await sleep(10_000)
    let since = now()
    await sleep(60_000)
    const open = mine(since)
    await visibility("hidden")
    since = now()
    await sleep(60_000)
    const hidden = mine(since)
    since = now()
    await visibility("visible")
    await sleep(5000)
    const refocus = mine(since)
    await sleep(10_000)
    await context.setOffline(true)
    await sleep(3000)
    since = now()
    await context.setOffline(false)
    await sleep(5000)
    const reconnect = mine(since)
    return { spec, open, hidden, refocus, reconnect }
  } catch (error) {
    return { spec, error: error.message.split("\n")[0] }
  } finally {
    await context.close()
  }
}

async function newContext(extra = {}) {
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
  const cookies = { "pb-dev-session": "rows", "pb-workspace": "personal", "pb-dev-csrf": "stub", ...extra }
  await context.addCookies(Object.entries(cookies).map(([name, value]) => ({ name, value, url: origin })))
  return context
}

let next
let browser
try {
  const stubPort = await listen(control, Number(process.env.STUB_PORT ?? (process.env.ORIGIN ? 4171 : 0)))
  upstream = process.env.ORIGIN
  if (!upstream) {
    const root = fileURLToPath(new URL("..", import.meta.url))
    if (!existsSync(join(root, ".next/BUILD_ID")))
      throw new Error("No production build: run `next build` first, or pass ORIGIN.")
    const free = createServer()
    const port = await listen(free)
    free.close()
    upstream = `http://127.0.0.1:${port}`
    next = spawn("node", ["node_modules/next/dist/bin/next", "start", "-p", String(port)], {
      cwd: root,
      env: {
        ...process.env,
        PAPERBOAT_SERVER_URL: `http://127.0.0.1:${stubPort}`,
        WORKOS_REDIRECT_URI: `${upstream}/auth/callback`,
        NEXT_TELEMETRY_DISABLED: "1",
      },
      stdio: ["ignore", "ignore", "inherit"],
    })
    for (
      let i = 0;
      i < 60 &&
      !(await fetch(`${upstream}/auth/sign-in`, { redirect: "manual" }).then(
        () => true,
        () => false,
      ));
      i++
    )
      await new Promise((resolve) => setTimeout(resolve, 500))
  }
  origin = `https://127.0.0.1:${await listen(proxy)}`
  const playwright = await import(process.env.PW_MODULE ?? "playwright-core")
  const chromium = playwright.chromium ?? playwright.default.chromium
  browser = await chromium.launch({
    args: [`--ignore-certificate-errors-spki-list=${spki}`],
    ...(process.env.PW_CHROMIUM && { executablePath: process.env.PW_CHROMIUM }),
  })
  console.log("      | page                       | visit  | usable  | requests in a row")
  for (const spec of pagesToCheck) {
    const context = await newContext()
    const page = await context.newPage()
    page.setDefaultTimeout(20_000)
    const click = (path) => page.locator(`a[href="${path}"]`).filter({ visible: true }).first().click()
    await measure(page, spec, "first", () => page.goto(origin + spec.path, { waitUntil: "commit" }))
    await settle()
    await measure(page, spec, "reload", () => page.reload({ waitUntil: "commit" }))
    await settle()
    const last = async () => {
      if (!spec.opensTab) return click(spec.via.at(-1))
      const [watched] = await Promise.all([context.waitForEvent("page"), click(spec.via.at(-1))])
      return { watched }
    }
    await measure(page, spec, "click", last, async () => {
      // A terminal has no sidebar: its boat crumb leads out.
      for (const path of spec.via.slice(0, -1)) {
        await click(path)
        await page.waitForURL(origin + path)
        await settle()
      }
    })
    await context.close()
  }
  if (process.env.IDLE !== "0") {
    serverLog = []
    console.log("      | page                       | open 60 s | focus after 60 s away | reconnect | reads")
    for (const { spec, error, open, hidden, refocus, reconnect } of await Promise.all(pagesToCheck.map(idle))) {
      const most = agreedIdle[spec.name]
      const counts = error ? [] : [open.length, refocus.length, reconnect.length]
      const ok = !error && counts.every((count, at) => count <= most[at] + 2)
      if (!ok) failed++
      results.push({ name: spec.name, ok })
      const cells = counts.map((count, at) => `${count} (≤${most[at]})`)
      console.log(
        `${ok ? "PASS" : "FAIL"}  | ${spec.name.padEnd(26)} | ${error ?? `${cells.join(" | ")}${hidden.length ? ` | ${hidden.length} WHILE HIDDEN` : ""}`}`,
      )
      if (error) continue
      for (const [what, list] of [
        ["open", open],
        ["hidden", hidden],
        ["focus", refocus],
        ["reconnect", reconnect],
      ])
        if (list.length) console.log(`        ${what}: ${tally(list, true).join(", ")}`)
    }
  }
} finally {
  await browser?.close()
  next?.kill()
  proxy.close()
  control.close()
  rmSync(scratch, { recursive: true, force: true })
}
console.log(failed ? `${failed} of ${results.length} rows FAIL` : `all ${results.length} rows PASS`)
process.exit(failed ? 1 : 0)
