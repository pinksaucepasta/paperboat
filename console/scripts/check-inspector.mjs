// Browser check: the Requests page of a temporary tunnel and of a lasting one, against scripts/pages-stub.mjs and a machine faked in the
// terminal worker's place (nothing is encrypted or sent anywhere): list, search, filters, the picked request, bodies by
// type, copy as curl, replay, edit and replay, a tunnel's other address, capture off, and the phone layout.
//   ORIGIN=http://127.0.0.1:3171 PW_MODULE=... PW_CHROMIUM=... node scripts/check-inspector.mjs [shots dir]
import { mkdirSync } from "node:fs"
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.argv[2]
if (shots) mkdirSync(shots, { recursive: true })
let failed = 0
const pass = (name, ok, note = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"} ${name}${note ? ` — ${note}` : ""}`)
}

/** Runs in the worker: the daemon's inspector API over fixed captures (inspectorapi/service.go). */
function machine() {
  const now = Date.now()
  let serial = 0
  const b64 = (text) => btoa(text)
  const record = (ago, ms, method, path, status, over = {}) => {
    const { type = "application/json", request = "", response = "", requestType = "application/json", ...rest } = over
    const at = now - ago * 1000
    return {
      id: `cap_${String(++serial).padStart(3, "0")}`,
      method,
      url: `http://localhost:3000${path}`,
      url_truncated: false,
      request_headers: {
        Accept: ["*/*"],
        "Accept-Encoding": ["gzip, br"],
        "User-Agent": ["Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/143.0 Safari/537.36"],
        "X-Forwarded-For": ["203.0.113.24"],
        "X-Forwarded-Host": ["grafana.tunnel.example.test"],
        "X-Forwarded-Proto": ["https"],
        ...(request && { "Content-Type": [requestType], "Content-Length": [String(request.length)] }),
        ...rest.headers,
      },
      response_headers: status ? { "Content-Type": [type], "Cache-Control": ["no-store"], Server: ["app"] } : null,
      headers_truncated: false,
      request_body: request,
      request_body_state: "complete",
      response_body: response,
      response_body_state: status ? "complete" : "dropped",
      response_status: status,
      error_code: "",
      state: "complete",
      request_bytes: request.length,
      response_bytes: response.length,
      started_at: new Date(at).toISOString(),
      ...(status && { responded_at: new Date(at + ms * 0.8).toISOString() }),
      finished_at: new Date(at + ms).toISOString(),
      ...rest,
      headers: undefined,
    }
  }
  const event = JSON.stringify({
    id: "evt_1042",
    type: "invoice.paid",
    data: { customer: "cus_81", amount: 4200, lines: [{ sku: "team", seats: 6 }] },
  })
  const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
  const sets = {}
  const make = () => [
    ...Array.from({ length: 18 }, (_, i) =>
      record(900 - i * 30, 12 + ((i * 37) % 90), "GET", `/api/dashboards/${100 + i}`, 200, {
        response: JSON.stringify({ id: 100 + i, title: `Dashboard ${i}` }),
      }),
    ),
    record(240, 31, "GET", "/assets/app-4f1c9a.js", 200, {
      type: "text/javascript",
      response: "export const start = () => {}",
      response_body_state: "truncated",
      response_bytes: 482_113,
    }),
    record(200, 8, "GET", "/logo.png", 200, {
      type: "image/png",
      response: png,
      response_body_encoding: "base64",
      response_bytes: 70,
    }),
    record(170, 44, "POST", "/login", 302, {
      request: "user=ada&next=%2Fhome",
      requestType: "application/x-www-form-urlencoded",
    }),
    record(130, 6, "GET", "/favicon.ico", 404, { type: "text/plain", response: "not found" }),
    record(110, 900_000, "GET", "/events", 200, {
      type: "text/event-stream",
      response: "data: one\n\n",
      response_body_state: "truncated",
      cut: true,
    }),
    record(100, 2140, "GET", "/api/reports?range=30d&format=csv", 200, {
      type: "text/csv",
      response: "day,visits\n2026-12-01,412\n2026-12-02,398\n",
    }),
    record(80, 3, "GET", "/socket", 101, {
      type: "",
      response_body_state: "unsupported",
      replay_ineligible: "stream_unsupported",
    }),
    record(60, 4, "GET", "/api/health", 0, { error_code: "origin_refused" }),
    record(30, 512, "POST", "/hooks/billing", 500, {
      request: event,
      response: '{"error":"no such customer","trace":["billing.apply","store.find"]}',
      headers: { "X-Signature": ["t=1766400000,v1=5f2b"] },
    }),
    record(5, 38, "POST", "/hooks/billing", 200, {
      request: event,
      response: '{"ok":true}',
      headers: { "X-Signature": ["t=1766400060,v1=91ac"] },
    }),
  ]
  const setOf = (route) =>
    (sets[route] ??= { records: route === "r2" ? [] : make(), enabled: route !== "r2", bodies: route !== "r2" })
  const reply = (status, body) => ({ result: { status, body } })
  const inspector = ({ method, path, query, body }) => {
    const set = setOf(query?.route ?? body?.route_id)
    if (path.endsWith("/policy")) {
      Object.assign(set, { enabled: body.enabled, bodies: body.capture_request_body })
      return reply(200, {})
    }
    if (path.endsWith("/replay")) {
      const from = set.records.find((each) => each.id === body.capture_id)
      if (body.edit?.path?.startsWith("/outside"))
        return reply(400, { code: "invalid_inspector_request", reason: "edit_path_outside" })
      const next = {
        ...record(0, 21, body.edit?.method ?? from.method, body.edit?.path ?? new URL(from.url).pathname, 200, {
          request: body.edit?.body ?? from.request_body,
          response: '{"ok":true}',
        }),
        replay_of: from.id,
      }
      for (const [name, values] of Object.entries(body.edit?.headers ?? {})) next.request_headers[name] = values
      next.started_at = new Date().toISOString()
      next.finished_at = new Date(Date.now() + 21).toISOString()
      set.records.push(next)
      return reply(200, { replay_record_id: next.id, response_status: 200 })
    }
    if (method === "DELETE") {
      set.records = []
      return reply(200, {})
    }
    if (path.endsWith("/records")) {
      const from = query.cursor ? set.records.findIndex((each) => each.id === query.cursor) + 1 : 0
      const open =
        set.enabled && set.records.length
          ? [
              {
                id: "open_1",
                method: "GET",
                url: "http://localhost:3000/api/live",
                started_at: new Date(now - 12_000).toISOString(),
              },
            ]
          : []
      return reply(200, {
        records: set.records.slice(from),
        next_cursor: "",
        open,
        missed: 0,
        enabled: set.enabled,
        bodies: set.bodies,
        raw: set.bodies,
      })
    }
    return reply(
      200,
      set.records.find((each) => path.endsWith(each.id)),
    )
  }
  const methods = {
    ready: () => true,
    createIdentity: () => ({ id: "identity", public_key_sha256: b64("key") }),
    inspectRoot: () => ({ root_key_id: "root", fingerprint: "0".repeat(64) }),
    connect: () => ({ id: "connection" }),
    inspectorRequest: (_, payload) => inspector(payload),
  }
  self.onmessage = ({ data }) => {
    if (data.type !== "call") return
    self.postMessage({ type: "result", id: data.id, value: methods[data.method]?.(...data.args) })
    if (data.method === "connect")
      setTimeout(
        () =>
          self.postMessage({
            type: "events",
            callbackID: data.callbackID,
            batch: { id: 1, events: [{ type: "state", connection_id: "connection", state: "connected" }] },
          }),
        20,
      )
  }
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
  await context.route("**/terminal/browser-terminal-worker.js*", (route) =>
    route.fulfill({ contentType: "text/javascript", body: `(${machine})()` }),
  )
  const expires_at = new Date(Date.now() + 3_600_000).toISOString()
  let owner = "m1"
  const asked = []
  await context.route("**/api/v1/inspector/**", (route) => {
    const path = new URL(route.request().url()).pathname
    const body = route.request().postDataJSON?.() ?? {}
    if (path.endsWith("/credentials")) asked.push(body)
    const data = path.endsWith("/browser-ticket")
      ? {
          role: "inspector",
          machine_id: owner,
          stream_url: "wss://edge.example.test/inspector",
          subprotocols: ["paperboat.browser-terminal.e2ee.v1", "pb-ticket.check"],
          owner_account_id: "acct",
          root_public_key: "key",
          root_fingerprint: "0".repeat(64),
          root_key_id: "root",
          expires_at,
        }
      : { credential_id: `cred_${asked.length}`, token: "check", expires_at }
    return route.fulfill({ contentType: "application/json", body: JSON.stringify({ data }) })
  })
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
