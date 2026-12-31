// Browser check: switching workspace switches every page. Each page is opened in Personal and switched to the team Acme in the header;
// it must then read exactly as if it had been opened in Acme, and never show a Personal row under Acme's name on the way there.
// Pages of one thing (a machine, tunnel, recording, recipe, vault, region) go to their list instead.
//   PW_CHROMIUM=<chrome> [PW_MODULE=<playwright-core index.mjs>] [CONSOLE_ORIGIN=<console already started on STUB_PORT>]
//   [ONLY=<regex of paths>] [JOBS=<pages checked at once, 3>] node scripts/check-workspace-switch.mjs
// It starts its own control plane: pages-stub.mjs, whose rows are named after the workspace the console asked for. A request that
// names none is answered for Personal, as the real server does.
import { spawn } from "node:child_process"
import { createServer } from "node:http"
import { complete, named, schemaOf, server as pages } from "./pages-stub.mjs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const listen = (server, port = 0) =>
  new Promise((done) => server.listen(port, "127.0.0.1", () => done(server.address().port)))

// ---- the control plane ---------------------------------------------------------------------------
const at = new Date(Date.now() - 3_600_000).toISOString()
const later = new Date(Date.now() + 30 * 86_400_000).toISOString()
/** Lists pages-stub leaves empty. */
const extra = {
  services: () => ({
    total: 1,
    items: [
      named("Service", {
        id: "svc1",
        name: "nas",
        fqdn: "nas.homelab.boats.example.test",
        kind: "host",
        scope: "machine",
        machine_id: "m1",
        machine_alias: "homelab",
        target: "192.168.1.20",
        ports: "22",
        address: "127.100.128.7",
        created_at: at,
        can_manage: true,
        can_maintain: true,
        reachable_by_you: true,
      }),
    ],
  }),
  activity: () => ({
    retention_days: 90,
    items: [
      named("ActivityEvent", {
        id: "ev1",
        occurred_at: at,
        workspace: "w",
        action: "machine.renamed",
        area: "machines",
        phrase: "renamed",
        actor: { kind: "user", id: "acc_0", email: "ana@example.test" },
        target: { kind: "machine", id: "m1", name: "homelab" },
        result: "succeeded",
        details: {},
      }),
    ],
  }),
  recipes: () => ({
    total: 1,
    pagination: { limit: 50, offset: 0, total: 1, next_offset: null },
    items: [named("RecipeView", { id: "rec1", name: "ci", created_at: at, updated_at: at, expires_at: later })],
  }),
  "api-tokens": () => ({
    total: 1,
    active_total: 1,
    ended_total: 0,
    items: [named("ApiToken", { id: "tok1", name: "runner", created_by: "acc_0", created_at: at, expires_at: later })],
  }),
  "env-vaults": () => ({ vaults: [named("EnvVault", { id: "v1", name: "deploy", recipes: [] })] }),
  "selfhost/regions": () => [{ id: "home-lab", name: "Home lab", node_prefix: "home-lab", machines: 1, ready: 1 }],
}
/** The workspace a request names in its query or path. Nothing named: Personal, like the server. */
const workspaceOf = (url) =>
  url.searchParams.get("workspace") ??
  url.searchParams.get("scope_id") ??
  url.pathname.match(/\/(?:teams|workspaces)\/([a-z0-9-]+)(?:\/|$)/)?.[1] ??
  "personal"
const names = new Set([
  "name",
  "alias",
  "machine_name",
  "machine_alias",
  "resource_name",
  "repository_name",
  "display_name",
  "hostname",
  "endpoint",
  "stable_endpoint",
])
/** Every name in a list's answer says which workspace it was read for. */
const mark = (value, workspace) =>
  Array.isArray(value)
    ? value.map((item) => mark(item, workspace))
    : value && typeof value === "object"
      ? Object.fromEntries(
          Object.entries(value).map(([key, child]) => [
            key,
            names.has(key) && typeof child === "string" && child
              ? child.replace(/^(https:\/\/)?([^.]+)/, `$1$2-of-${workspace}`)
              : mark(child, workspace),
          ]),
        )
      : value
const marked =
  /^\/v1\/(machines|publications|tunnels|terminal-sessions|config-sync\/status|usage|domains|services|activity|selfhost\/regions|teams\/[^/]+\/recordings|workspaces\/[^/]+\/(recipes|api-tokens|env-vaults))$/
const stubPort = await listen(pages)
const control = createServer(async (request, response) => {
  const url = new URL(request.url, "http://x")
  const chunks = []
  for await (const chunk of request) chunks.push(chunk)
  const send = (status, body, headers) => {
    response.writeHead(status, { "content-type": "application/json", "cache-control": "no-store", ...headers })
    response.end(typeof body === "string" ? body : JSON.stringify(body))
  }
  const make = extra[url.pathname.replace(/^\/v1\/(workspaces\/[^/]+\/)?/, "")]
  if (request.method === "GET" && make)
    return send(200, mark(complete(schemaOf(url.pathname.replace("/v1/", "")), { data: make() }), workspaceOf(url)))
  const answer = await fetch(`http://127.0.0.1:${stubPort}${request.url}`, {
    method: request.method,
    headers: { cookie: request.headers.cookie ?? "", "content-type": "application/json" },
    ...(chunks.length && { body: Buffer.concat(chunks) }),
  })
  const text = await answer.text()
  if (request.method !== "GET" || !answer.ok || !marked.test(url.pathname))
    return send(answer.status, text, { etag: '"1"' })
  send(200, mark(JSON.parse(text), workspaceOf(url)))
})
const controlPort = await listen(control, Number(process.env.STUB_PORT ?? 0))

// ---- the console ---------------------------------------------------------------------------------
let origin = process.env.CONSOLE_ORIGIN
let next
if (!origin) {
  const probe = createServer()
  const port = await listen(probe)
  await new Promise((done) => probe.close(done))
  next = spawn("bunx", ["next", "dev", "-p", String(port)], {
    cwd: new URL("..", import.meta.url).pathname,
    stdio: "ignore",
    detached: true,
    env: {
      ...process.env,
      PAPERBOAT_SERVER_URL: `http://127.0.0.1:${controlPort}`,
      WORKOS_REDIRECT_URI: `http://127.0.0.1:${port}/auth/callback`,
      NEXT_TELEMETRY_DISABLED: "1",
    },
  })
  origin = `http://127.0.0.1:${port}`
  for (
    let i = 0;
    i < 240 &&
    !(await fetch(origin + "/auth/sign-in").then(
      () => true,
      () => false,
    ));
    i++
  )
    await new Promise((r) => setTimeout(r, 1000))
}

// ---- the pages -----------------------------------------------------------------------------------
/** Lists: after the switch they read as opened in Acme. `rows` false: the page has no row named after a workspace. */
const lists = [
  { path: "/" },
  { path: "/terminals" },
  { path: "/terminals?machine=m1", to: "/terminals" },
  { path: "/terminals?view=recordings" },
  { path: "/tunnels" },
  { path: "/tunnels?machine=m1", to: "/tunnels" },
  { path: "/?tab=services" },
  { path: "/?tab=services&service=svc1&q=nas", to: "/?tab=services" },
  { path: "/files" },
  { path: "/files?machine=m1", to: "/files", rows: false },
  { path: "/recipes" },
  { path: "/environment", rows: false },
  { path: "/environment/vaults" },
  { path: "/config" },
  { path: "/network/domains" },
  { path: "/network/regions" },
  { path: "/usage" },
  { path: "/logs" },
  { path: "/access", rows: false },
  { path: "/access?tab=tokens" },
  { path: "/billing", rows: false },
  { path: "/team", rows: false },
]
/** One thing of the old workspace: it closes, and its list opens. */
const things = [
  ["/machines/m1", "/"],
  ["/machines/m1/terminals", "/"],
  ["/tunnels/tunnel_p1", "/tunnels"],
  ["/tunnels/tunnel_p1/inspect", "/tunnels"],
  ["/tunnels/tunnel_t1", "/tunnels"],
  ["/recordings/rec_2", "/terminals?view=recordings"],
  ["/recipes/ci", "/recipes"],
  ["/recipes/ci/edit", "/recipes"],
  ["/environment/vaults/deploy", "/environment/vaults"],
  ["/network/regions/home-lab", "/network/regions"],
]
const only = new RegExp(process.env.ONLY ?? ".")

const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
const { hostname } = new URL(origin)
const results = []
const log = (ok, step, detail = "") => {
  results.push(ok)
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${!ok && detail ? `  (${detail})` : ""}`)
}
async function open(path, workspace) {
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
  // Only what the server sends counts here, not a row count this browser remembered.
  await context.addCookies(
    [
      ["pb-dev-session", "rows"],
      ["pb-workspace", workspace],
    ].map(([name, value]) => ({ name, value, domain: hostname, path: "/" })),
  )
  const page = await context.newPage()
  page.setDefaultTimeout(60_000)
  await page.goto(origin + path, { waitUntil: "load", timeout: 180_000 })
  await settled(page)
  return page
}
const main = (page) =>
  page.evaluate(() =>
    [...document.querySelectorAll("main")]
      .filter((el) => el.checkVisibility())
      .map((el) => el.innerText)
      .join("\n")
      .replace(/\s+/g, " ")
      .replace(/support_[\w-]+|\b\d+m \d+s\b|\b\d+ (minutes?|hours?)\b/g, "…")
      .replace(/(\d+ )?Search Ctrl K/, "Search"),
  )
const busy = (page) =>
  page.evaluate(() => [...document.querySelectorAll("[data-slot=skeleton]")].some((el) => el.checkVisibility()))
/** No placeholder left and the text is still for a second. */
async function settled(page) {
  let before
  for (let i = 0; i < 40; i++) {
    const now = await main(page)
    if (now && now === before && !now.includes("Checking…") && !(await busy(page))) return now
    before = now
    await page.waitForTimeout(500)
  }
  return before
}
const crumb = (page) => page.locator("header [data-slot=popover-trigger]:visible").first()
const where = (page) => new URL(page.url()).pathname + new URL(page.url()).search
/** Switches in the header and reads the page while Acme's answers are held back. */
async function change(page) {
  await page.route("**/api/v1/**", async (route) => {
    await new Promise((done) => setTimeout(done, 700))
    await route.continue().catch(() => {})
  })
  await page.keyboard.press("Escape") // an open service covers the page
  await crumb(page).click()
  await page.getByRole("option", { name: /^A?\s*Acme/ }).click()
  await page.waitForFunction(() =>
    [...document.querySelectorAll("header [data-slot=popover-trigger]")].some(
      (el) => el.checkVisibility() && el.innerText.includes("Acme"),
    ),
  )
  await page.waitForTimeout(250)
  const during = await main(page)
  await page.unroute("**/api/v1/**")
  return during
}
const own = /\S+-of-personal\S*/
try {
  const checkList = async ({ path, to = path, rows = true }) => {
    const fresh = await open(to, "acme")
    let expected = await settled(fresh)
    const page = await open(path, "personal")
    const first = await settled(page)
    if (rows) log(own.test(first), `${path}: Personal shows Personal's rows`, first.slice(0, 160))
    const during = await change(page)
    log(!own.test(during), `${path}: no Personal row under Acme while it loads`, during.match(own)?.[0])
    await page.waitForTimeout(1000)
    let after = await settled(page)
    // A slow answer can still be on its way in either window: read both again until they agree, for 30 seconds.
    for (let i = 0; i < 60 && after !== expected; i++) {
      await page.waitForTimeout(500)
      ;[after, expected] = await Promise.all([main(page), main(fresh)])
    }
    await fresh.context().close()
    if (rows) log(/-of-acme/.test(after), `${path}: Acme's rows`, after.match(own)?.[0] ?? after.slice(0, 160))
    const differs = [...after].findIndex((char, i) => char !== expected[i])
    log(
      after === expected,
      `${path}: reads as opened in Acme`,
      `…${after.slice(Math.max(0, differs - 30), differs + 60)}… not …${expected.slice(Math.max(0, differs - 30), differs + 60)}…`,
    )
    log(where(page) === to, `${path}: address ${to}`, where(page))
    await page.context().close()
  }
  const checkThing = async ([path, list]) => {
    const page = await open(path, "personal")
    await change(page)
    await page.waitForURL(origin + list, { timeout: 30_000 }).catch(() => {})
    log(where(page) === list, `${path}: closes and opens ${list}`, where(page))
    await page.context().close()
  }
  // A page number, and a switch made in another tab.
  const checkPaging = async () => {
    const page = await open("/tunnels?page=2", "personal")
    await change(page)
    await settled(page)
    log(where(page) === "/tunnels", "a page number does not follow to the other workspace", where(page))
    await page.context().close()
    const tab = await open("/tunnels/tunnel_t1", "personal")
    await tab.evaluate(() => {
      document.cookie = "pb-workspace=acme; Path=/"
      window.dispatchEvent(new Event("focus"))
    })
    await tab.waitForURL(origin + "/tunnels", { timeout: 30_000 }).catch(() => {})
    log(where(tab) === "/tunnels", "a switch in another tab closes this tab's tunnel too", where(tab))
    await tab.context().close()
  }
  const queue = [
    ...lists.filter((entry) => only.test(entry.path)).map((entry) => [entry.path, () => checkList(entry)]),
    ...things.filter(([path]) => only.test(path)).map((entry) => [entry[0], () => checkThing(entry)]),
    ...(only.test("paging") ? [["paging", checkPaging]] : []),
  ]
  await Promise.all(
    Array.from({ length: Number(process.env.JOBS ?? 3) }, async () => {
      for (let next; (next = queue.shift());)
        await next[1]().catch((error) =>
          log(false, `${next[0]}: the check ran to its end`, String(error).slice(0, 600)),
        )
    }),
  )
} catch (error) {
  log(false, "the check ran to its end", String(error).slice(0, 600))
} finally {
  await browser.close()
  if (next) process.kill(-next.pid, "SIGTERM")
  control.close()
  pages.close()
}
console.log(`${results.filter(Boolean).length}/${results.length} passed`)
process.exit(results.every(Boolean) ? 0 : 1)
