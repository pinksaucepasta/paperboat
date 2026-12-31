// Browser check of Network > Regions with your own servers: the empty state, a new region (name and ID), its empty page, Add node
// (name, ID, ports, install command, the live wait, a refused line, what it runs, its ports), the server list, a server's panel
// (roles with the outage question, ports closed at the server or at the cloud provider, Check again, name and ID, Remove), Rename and
// Remove region, and that Paperboat's own regions are never listed.
// It runs the console from this checkout against a small stub control plane (no real server, nothing is sent or changed).
// usage: node scripts/check-regions.mjs            PW_MODULE=<playwright-core index.js> PW_CHROMIUM=<chrome path> when not installed
// SHOTS=<folder> keeps pictures of every screen: desktop and phone, dark and light. It starts `next dev` on a free port. Exits 1 when a step fails.
import { createServer } from "node:http"
import { spawn } from "node:child_process"
import { createServer as net } from "node:net"
import { fileURLToPath } from "node:url"

const playwright = await import(process.env.PW_MODULE ?? "playwright-core")
const chromium = playwright.chromium ?? playwright.default.chromium
const freePort = () =>
  new Promise((resolve) => {
    const s = net().listen(0, "127.0.0.1", () => {
      const { port } = s.address()
      s.close(() => resolve(port))
    })
  })

const nowIso = () => new Date().toISOString()
const state = {
  regions: [], // { id, name }
  servers: [], // SelfhostServer
  join: undefined,
  pool: "mixed", // the relay pool
  own: false, // the workspace's tunnels are served from home-lab
  posts: { create: [], code: [], rename: [], join: [], change: [], check: [], remove: [], deleteRegion: [] },
  inUse: false, // a workspace's regions name the region: DELETE answers 409 region_in_use
  unstubbed: new Set(),
}
// shared/edgeports ServerPorts
const rules = (tunnels, relay, closed = []) =>
  [
    ["tcp", "7277", "pairing"],
    ...(tunnels
      ? [
          ["tcp", "443", "https"],
          ["udp", "443", "http3"],
          ["tcp", "80", "http"],
          ["tcp", "7272", "carrier"],
          ["udp", "7273", "carrier"],
          ["tcp", "10000-59999", "tcp_tunnels"],
          ["udp", "10000-59999", "udp_tunnels"],
        ]
      : []),
    ...(relay
      ? [
          ["tcp", "7274", "relay"],
          ["udp", "7274", "relay_address"],
          ["udp", "7275", "relay"],
        ]
      : []),
    ...(relay && !tunnels ? [["tcp", "443", "relay_web", true]] : []),
  ].map(([protocol, ports, use]) => ({
    protocol,
    ports,
    use,
    state: closed.includes(`${protocol} ${ports}`) ? "closed" : "open",
  }))
const role = (on = true, over = {}) => ({ on, ready: on, ...over })
const server = (id, name, over = {}) => ({
  server_id: `srv_${id}`,
  id,
  name,
  region: "home-lab",
  address: "203.0.113.7",
  created_at: nowIso(),
  paired: true,
  last_seen_at: nowIso(),
  version: "1.4.0",
  tunnels: role(),
  relay: role(),
  ports: { rules: rules(true, true), checked_at: nowIso(), checking: false },
  ...over,
})
const ready = (v) => [v.tunnels, v.relay].every((r) => !r.on || r.ready)
const regionList = () =>
  state.regions.map((region) => {
    const own = state.servers.filter((v) => v.region === region.id)
    return {
      id: region.id,
      name: region.name,
      node_prefix: region.id,
      machines: own.length,
      ready: own.filter(ready).length,
    }
  })

const json = (response, status, body) => {
  response.writeHead(status, { "content-type": "application/json" })
  response.end(JSON.stringify(body))
}
const ok = (response, data, status = 200) => json(response, status, { data })
const fail = (response, status, code, message) => json(response, status, { error: { code, message } })

const read = (request) =>
  new Promise((resolve) => {
    let body = ""
    request.on("data", (c) => (body += c))
    request.on("end", () => resolve(body ? JSON.parse(body) : {}))
  })

const api = createServer(async (request, response) => {
  const url = new URL(request.url, "http://x")
  const path = url.pathname.replace(/^\/v1\//, "")
  const method = request.method
  const get = method === "GET"
  if (path === "auth/csrf") return ok(response, { csrf_token: "stub" })
  if (get && path === "me")
    return ok(response, {
      id: "usr_1",
      email: "ana@example.test",
      display_name: "Ana",
      status: "active",
      role: "user",
      workos_subject: "sub_1",
    })
  if (get && path === "workspaces")
    return ok(response, {
      items: [
        { id: "personal", name: "Personal", kind: "personal", role: "owner", default_access: { tunnels: "public" } },
      ],
    })
  if (get && path === "announcements") return ok(response, { banner: null, notices: [], unread: 0 })
  if (get && path === "client-configuration")
    return ok(response, {
      installer_base_url: "https://get.example.test",
      features: state.ownServer ? ["own_accounts"] : ["billing"],
    })
  if (get && path === "relays")
    return ok(response, {
      items: state.ownServer ? [] : [{ id: "fsn1", name: "Falkenstein", status: "ready" }],
      observed_at: nowIso(),
    })
  if (get && path === "edges")
    return ok(response, {
      items: state.ownServer
        ? []
        : [
            { id: "fsn1", name: "Falkenstein", status: "ready" },
            { id: "hel1", name: "Helsinki", status: "ready" },
          ],
      observed_at: nowIso(),
    })
  if (get && path === "edges/pair")
    return ok(
      response,
      state.own
        ? { kind: "self_hosted", automatic: false, primary: { id: "home-lab", name: "Home lab", status: "ready" } }
        : {
            kind: "managed",
            automatic: true,
            primary: { id: "fsn1", name: "Falkenstein", status: "ready" },
            fallback: { id: "hel1", name: "Helsinki", status: "ready" },
          },
    )
  if (path.startsWith("selfhost/pools/"))
    return ok(response, { mode: path.endsWith("tunnel") ? "managed-only" : state.pool, installation_ids: [] })

  if (get && path === "selfhost/regions") return ok(response, regionList())
  if (method === "POST" && path === "selfhost/regions") {
    const body = await read(request)
    state.posts.create.push(body)
    const taken = state.regions.find((region) => region.name.toLowerCase() === String(body.name).trim().toLowerCase())
    if (taken) return fail(response, 409, "region_exists", `A region called “${taken.name}” already exists.`)
    const region = { id: body.id, name: String(body.name).trim() }
    state.regions.push(region)
    return ok(response, { ...region, node_prefix: region.id, machines: 0, ready: 0 }, 201)
  }
  const regionPath = path.match(/^selfhost\/regions\/([^/]+)$/)
  if (method === "PATCH" && regionPath) {
    const body = await read(request)
    state.posts.rename.push(body)
    const region = state.regions.find((item) => item.id === regionPath[1])
    if (!region) return fail(response, 404, "region_not_found", "Region not found.")
    region.name = String(body.name).trim()
    return ok(
      response,
      regionList().find((item) => item.id === region.id),
    )
  }
  if (method === "DELETE" && regionPath) {
    state.posts.deleteRegion.push(regionPath[1])
    if (state.inUse)
      return fail(
        response,
        409,
        "region_in_use",
        "Switch your workspace's regions away from this region first, then remove it.",
      )
    state.regions = state.regions.filter((item) => item.id !== regionPath[1])
    return ok(response, null)
  }

  if (get && path === "selfhost/ports")
    return ok(
      response,
      rules(true, true).map(({ state: _, ...rule }) => rule),
    )
  if (get && path === "selfhost/servers")
    return ok(response, {
      items: state.servers,
      total: state.servers.length,
      pagination: { limit: 50, offset: 0, total: state.servers.length, next_offset: null },
    })
  // A code for a node Bob has in his region "eu": no answer names it.
  if (method === "POST" && path === "selfhost/share-codes/inspect")
    return (await read(request)).code === "GOOD-CODE"
      ? ok(response, {})
      : fail(response, 409, "share_code_invalid", "This code does not work.")
  if (method === "POST" && path === "selfhost/shared-servers") {
    const body = await read(request)
    state.posts.code.push(body)
    if (state.posts.code.length === 1) return fail(response, 409, "share_code_invalid", "Somebody was faster.")
    state.servers.push(server(`${body.region}-${body.node_id}`, body.name, { region: body.region }))
    return ok(response, state.servers.at(-1), 201)
  }
  if (method === "POST" && path === "selfhost/joins") {
    const body = await read(request)
    state.posts.join.push(body)
    if (body.node_id === "taken")
      return fail(response, 409, "server_exists", "“Old box” already has the ID taken. Type another one.")
    state.join = { join_id: "join1", expires_at: new Date(Date.now() + 3_600_000).toISOString() }
    return ok(
      response,
      {
        ...state.join,
        command:
          "curl -fsSL https://get.example.test/selfhost | PAPERBOAT_JOIN=pbj_0123456789abcdefghijklmnopqrstuvwxyzABCDEF sh -s -- --api https://api.example.test",
      },
      201,
    )
  }
  if (get && path === "selfhost/joins/join1") return ok(response, state.join)
  const one = path.match(/^selfhost\/servers\/([^/]+)(\/port-check)?$/)
  const target = one && state.servers.find((v) => v.server_id === one[1])
  if (one && !target) return fail(response, 404, "server_not_found", "Server not found.")
  if (target && one[2] && method === "POST") {
    state.posts.check.push(target.id)
    target.ports = { ...target.ports, checking: true }
    setTimeout(
      () =>
        (target.ports = { rules: rules(target.tunnels.on, target.relay.on), checked_at: nowIso(), checking: false }),
      2_000,
    )
    return ok(response, target)
  }
  if (target && method === "PATCH") {
    const body = await read(request)
    state.posts.change.push(body)
    for (const name of ["tunnels", "relay"]) if (name in body) target[name] = role(body[name])
    for (const name of ["id", "name"]) if (name in body) target[name] = body[name]
    target.ports = { ...target.ports, rules: rules(target.tunnels.on, target.relay.on) }
    return ok(response, target)
  }
  if (target && method === "DELETE") {
    state.posts.remove.push(target.id)
    state.servers = state.servers.filter((v) => v !== target)
    return ok(response, {})
  }
  if (get) {
    state.unstubbed.add(path)
    return ok(response, { items: [], total: 0, pagination: { limit: 50, offset: 0, total: 0, next_offset: null } })
  }
  return fail(response, 404, "not_found", "stub")
})
await new Promise((resolve) => api.listen(0, "127.0.0.1", resolve))
const apiPort = api.address().port
const port = await freePort()
const next = spawn("bunx", ["next", "dev", "-p", String(port)], {
  cwd: fileURLToPath(new URL("..", import.meta.url)),
  env: {
    ...process.env,
    PAPERBOAT_SERVER_URL: `http://127.0.0.1:${apiPort}`,
    WORKOS_REDIRECT_URI: `http://127.0.0.1:${port}/auth/callback`,
    NEXT_TELEMETRY_DISABLED: "1",
  },
  stdio: process.env.DEBUG ? "inherit" : "ignore",
})
let failed = 0
const check = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const text = async (locator) => ((await locator.innerText()) ?? "").replace(/\s+/g, " ").trim()
let browser
let page
try {
  const origin = `http://127.0.0.1:${port}`
  for (let i = 0; i < 120; i++) {
    if (
      await fetch(origin + "/auth/sign-in").then(
        () => true,
        () => false,
      )
    )
      break
    await new Promise((r) => setTimeout(r, 1000))
  }
  browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 } })
  await context.addCookies([{ name: "pb-dev-session", value: "stub", url: origin }])
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin }).catch(() => {})
  page = await context.newPage()
  if (process.env.DEBUG)
    page.on("console", (message) => console.log(`[browser ${message.type()}]`, message.text().slice(0, 300)))
  const overflow = () =>
    page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
  const slow = { timeout: 60_000 }
  // While a page loads, React's streamed copy of it is in the DOM too, hidden. Two visible ones still fail.
  const shown = (text) => page.getByText(text).filter({ visible: true })
  const desk = { width: 1440, height: 900 }
  const phone = { width: 390, height: 844 }
  const picture = async (name) => {
    if (!process.env.SHOTS) return
    for (const colorScheme of ["dark", "light"]) {
      await page.emulateMedia({ colorScheme })
      await page.waitForTimeout(150)
      await page.screenshot({ path: `${process.env.SHOTS}/${name}-${colorScheme}.png` })
    }
  }
  // Every screen: no sideways scrolling at phone width, and with SHOTS pictures of both sizes, dark and light.
  const screen = async (name) => {
    await page.waitForTimeout(400) // the dialog's or panel's own movement
    await picture(`${name}-desk`)
    await page.setViewportSize(phone)
    await page.waitForTimeout(400)
    check(
      `${name}: nothing wider than a phone`,
      (await overflow()) <= 0 &&
        (await page.locator("[role=dialog]").evaluateAll((all) => all.every((el) => el.scrollWidth <= el.clientWidth))),
      `${await overflow()}px`,
    )
    await picture(`${name}-phone`)
    await page.setViewportSize(desk)
    await page.waitForTimeout(200)
  }

  // 1. No regions.
  await page.goto(`${origin}/network/regions`, { timeout: 120_000 })
  await shown("Run your own nodes in a region you name").waitFor(slow)
  check(
    "empty: adding a region is the only way in",
    (await page.getByRole("button", { name: "Add region" }).isVisible()) &&
      (await page.getByRole("button", { name: "Add node" }).count()) === 0,
  )
  await screen("1-no-regions")
  state.ownServer = true
  await page.reload()
  await shown(
    /Until a node is added, tunnels and terminals in the browser do not work and some computers cannot connect/,
  ).waitFor(slow)
  await screen("1-no-node-at-all")
  state.ownServer = false
  await page.reload()
  await shown("Run your own nodes in a region you name").waitFor(slow)
  check(
    "empty: the hosted service says nothing about missing nodes",
    (await page.getByText(/Until a node is added/).count()) === 0,
  )

  // 2. New region: the ID is suggested from the name and shown where it will stand.
  await page.getByRole("button", { name: "Add region" }).first().click()
  let dialog = page.getByRole("dialog")
  await dialog.getByLabel("Name").fill("Home lab")
  check(
    "new region: the ID follows the name",
    (await dialog.getByLabel("ID", { exact: true }).inputValue()) === "home-lab",
  )
  check(
    "new region: shows the address it will be part of",
    (await text(dialog)).includes("home-lab.your-domain.com:12345"),
    await text(dialog),
  )
  await screen("2-new-region")
  await dialog.getByLabel("ID", { exact: true }).fill("home lab")
  check(
    "new region: an ID with a space is refused",
    await dialog.getByRole("button", { name: "Create region" }).isDisabled(),
  )
  await dialog.getByLabel("ID", { exact: true }).fill("home-lab")
  await dialog.getByRole("button", { name: "Create region" }).click()
  const listRow = page.locator('tr[data-region="home-lab"]:visible')
  await listRow.waitFor(slow)
  check(
    "new region: name and ID are sent",
    JSON.stringify(state.posts.create.at(-1)) === JSON.stringify({ name: "Home lab", id: "home-lab" }),
    JSON.stringify(state.posts.create),
  )
  check(
    "region row: name, ID, 0 nodes, No nodes",
    /Home lab home-lab 0 nodes/.test(await text(listRow)) &&
      (await listRow.locator("[data-region-status]").getAttribute("data-region-status")) === "No nodes",
    await text(listRow),
  )
  await page.getByRole("button", { name: "Add region" }).first().click()
  await dialog.getByLabel("Name").fill("home LAB")
  await dialog.getByRole("button", { name: "Create region" }).click()
  await dialog.getByText("A region called “Home lab” already exists.").waitFor(slow)
  check("new region: a taken name is said in the dialog", true)
  await dialog.getByRole("button", { name: "Cancel" }).click()
  await dialog.waitFor({ state: "detached" })

  // 3. The empty region.
  await listRow.getByRole("link").click()
  await page.waitForURL("**/network/regions/home-lab", slow)
  const card = page.locator("main main:visible") // the page's own main sits inside the layout's
  const regionStatus = page.locator('div[data-region="home-lab"] [data-region-status="Ready"]')
  await card.getByText("No nodes yet").waitFor(slow)
  check(
    "empty region: loads, with one way to add a server",
    (await card.getByRole("button", { name: "Add node" }).count()) === 1 &&
      (await card.getByText(/Couldn.t load/).count()) === 0,
  )
  check("empty region: no Edges and Relays", !/Add edge|Add relay|Edges|Relays/.test(await text(card)))
  await screen("3-empty-region")

  // 4. Add node: name and ID, the ports, then one line.
  await card.getByRole("button", { name: "Add node" }).click()
  await dialog.getByRole("heading", { name: "Add node to Home lab" }).waitFor()
  await dialog.locator("[data-protocol] dd").filter({ hasText: /\d/ }).first().waitFor(slow)
  const lines = await dialog.locator("[data-protocol] dd").allInnerTexts()
  check(
    "add server: two lines, TCP and UDP, ascending with neighbours joined",
    lines.join(" | ") === "80, 443, 7272, 7274, 7277, 10000-59999 | 443, 7273-7275, 10000-59999",
    lines.join(" | "),
  )
  check("add server: what each port does is closed", (await dialog.locator("[data-port]").count()) === 0)
  await dialog.getByRole("button", { name: "What each port does" }).click()
  await dialog.locator("[data-port]").first().waitFor(slow)
  const ports = await dialog.locator("[data-port]").evaluateAll((rows) => rows.map((row) => row.dataset.port))
  check(
    "add server: every port",
    ports.join() ===
      "TCP 7277,TCP 443,UDP 443,TCP 80,TCP 7272,UDP 7273,TCP 10000-59999,UDP 10000-59999,TCP 7274,UDP 7274,UDP 7275",
    ports.join(),
  )
  check("add server: no command before there is a node", (await dialog.locator("code").count()) === 0)
  check(
    "add server: a name and a node ID are suggested behind the region",
    (await dialog.getByLabel("Node ID").inputValue()) === "1" &&
      (await dialog.getByText("home-lab-", { exact: true }).count()) === 1,
    await dialog.getByLabel("Name").inputValue(),
  )
  await dialog.getByLabel("Name").fill("Frankfurt")
  await screen("4-add-server")
  await dialog.getByLabel("Node ID").fill("taken")
  await dialog.getByRole("button", { name: "Get install command" }).click()
  await dialog.getByText("“Old box” already has the ID taken.").waitFor(slow)
  check("add server: a taken ID is said in the dialog", true)
  await dialog.getByLabel("Node ID").fill("fra-1")
  await dialog.getByRole("button", { name: "Get install command" }).click()
  await dialog.getByRole("heading", { name: "Run this command on Frankfurt" }).waitFor(slow)
  check(
    "add server: region, node ID and name are sent",
    JSON.stringify(state.posts.join.at(-1)) ===
      JSON.stringify({ region: "home-lab", node_id: "fra-1", name: "Frankfurt" }),
    JSON.stringify(state.posts.join.at(-1)),
  )
  const line = await text(dialog.locator("code").first())
  check(
    "add server: exactly one line, which installs and adds it",
    (await dialog.locator("code").count()) === 1 && /curl .* PAPERBOAT_JOIN=pbj_/.test(line),
    line,
  )
  check("add server: nothing to paste back", (await dialog.locator("input").count()) === 0)
  await dialog.getByText("Waiting for the node").waitFor(slow)
  await screen("5-install-line")

  // 5. pbh tried and the port was closed: the dialog says so while it waits.
  state.join = {
    ...state.join,
    failure: "TCP 7277 on 203.0.113.7 does not answer. Open it in the node’s firewall and at your cloud provider.",
  }
  await dialog.getByText(/TCP 7277 on 203.0.113.7 does not answer/).waitFor(slow)
  check(
    "add server: a failed try is shown while it keeps waiting",
    await dialog.getByText("Waiting for the node").isVisible(),
  )
  await screen("6-port-closed-while-waiting")

  // 6. The server is added: what it runs, and a closed port at the cloud provider.
  state.servers.push(
    server("fra-1", "Frankfurt", {
      ports: { rules: rules(true, true, ["tcp 7272"]), checked_at: nowIso(), checking: false },
    }),
  )
  state.join = { join_id: "join1", expires_at: state.join.expires_at, server_id: "srv_fra-1" }
  await dialog.getByText("Frankfurt is added").waitFor(slow)
  check(
    "added: it runs tunnels and the relay",
    (await dialog.getByRole("switch", { name: "Tunnels" }).isChecked()) &&
      (await dialog.getByRole("switch", { name: "Relay" }).isChecked()),
  )
  check(
    "added: names the closed port and who has to open it",
    /Closed: 7272/.test(await text(dialog.locator('[data-protocol="tcp"]'))) &&
      /lets TCP 7272 in, so your cloud provider’s firewall blocks it/.test(await text(dialog)),
    await text(dialog.locator("[data-closed-ports]")),
  )
  await screen("7-added-port-closed")
  await dialog.getByRole("button", { name: "Check again" }).click()
  await dialog.getByText("Checking. This can take a minute.").waitFor(slow)
  await dialog.locator("[data-closed-ports]").waitFor({ state: "detached", ...slow })
  await dialog.getByRole("button", { name: "What each port does" }).click()
  check(
    "check again: asked once, then every port is open",
    state.posts.check.join() === "fra-1" && (await dialog.getByText("Open", { exact: true }).count()) === 11,
    state.posts.check.join(),
  )
  await screen("8-added-all-open")
  await dialog.getByRole("button", { name: "Done" }).click()
  await dialog.waitFor({ state: "detached" })

  // 7. The list: one row per server.
  state.servers.push(
    server("fra-2", "Backup box", {
      address: "203.0.113.8",
      tunnels: role(false),
      ports: { rules: rules(false, true), checked_at: nowIso(), checking: false },
    }),
    server("ny-1", "Old laptop", {
      address: "203.0.113.9",
      ports: {
        rules: rules(true, true, ["tcp 7272", "udp 7273"]),
        checked_at: nowIso(),
        checking: false,
        firewall: "ufw",
      },
    }),
  )
  const row = (id) => card.locator(`[data-server="${id}"]`)
  await row("ny-1").waitFor(slow)
  await regionStatus.waitFor(slow)
  check(
    "list: name, ID, what it runs, Ready",
    /Frankfurt fra-1 Tunnels and relay/.test(await text(row("fra-1"))) &&
      (await row("fra-1").locator('[data-server-status="Ready"]').count()) === 1,
    await text(row("fra-1")),
  )
  check(
    "list: a server that only relays",
    /Relay/.test(await text(row("fra-2"))) &&
      (await row("fra-2").locator('[data-server-status="Ready"]').count()) === 1,
    await text(row("fra-2")),
  )
  check("list: closed ports are counted", /2 ports are closed/.test(await text(row("ny-1"))), await text(row("ny-1")))
  await screen("9-servers")

  // 8. A server's panel: its own firewall blocks two ports.
  await row("ny-1").getByRole("button", { name: "Old laptop" }).click()
  await dialog.getByRole("heading", { name: "Old laptop" }).waitFor(slow)
  const closed = await text(dialog.locator("[data-closed-ports]"))
  check(
    "panel: its own firewall, with the line for the closed ports only",
    closed.includes("own firewall (ufw) blocks TCP 7272 and UDP 7273") &&
      closed.includes("proto tcp to any port 7272 ") &&
      closed.endsWith("proto udp to any port 7273"),
    closed,
  )
  await dialog.locator("[data-closed-ports]").scrollIntoViewIfNeeded()
  await screen("10-panel-own-firewall")
  await page.keyboard.press("Escape")
  await dialog.waitFor({ state: "detached" })

  // 9. Roles. Another server takes over the relay: no question. The last one for tunnels: says what goes offline.
  state.own = true
  state.servers = state.servers.filter((v) => v.id !== "ny-1")
  await page.reload()
  await row("fra-1").getByRole("button", { name: "Frankfurt" }).click()
  await dialog.getByRole("heading", { name: "Frankfurt" }).waitFor(slow)
  await screen("11-panel")
  await dialog.getByRole("switch", { name: "Relay" }).click()
  await dialog.getByText("Off on this node.").waitFor(slow)
  check(
    "roles: the relay goes off without a question while Paperboat's relays help",
    JSON.stringify(state.posts.change.at(-1)) === '{"relay":false}',
    JSON.stringify(state.posts.change),
  )
  const alert = page.getByRole("alertdialog")
  await page.waitForTimeout(1_000) // the pair of regions is read
  await dialog.getByRole("switch", { name: "Tunnels" }).click()
  await alert.getByText("No other node serves your tunnels. They go offline.").waitFor(slow)
  check("roles: the last server for tunnels asks first", state.posts.change.length === 1)
  await screen("12-turn-off-last")
  await alert.getByRole("button", { name: "Turn off" }).click()
  await alert.waitFor({ state: "detached" })
  check(
    "roles: then it is sent",
    JSON.stringify(state.posts.change.at(-1)) === '{"tunnels":false}',
    JSON.stringify(state.posts.change),
  )

  // 10. Name can change; ID is fixed.
  check(
    "name and ID: ID is shown as plain text, not editable",
    (await dialog.getByLabel("ID", { exact: true }).count()) === 0 && (await text(dialog)).includes("fra-1"),
    await text(dialog),
  )
  await dialog.getByLabel("Name").fill("Frankfurt main")
  await dialog.getByRole("button", { name: "Save", exact: true }).click()
  await dialog.getByRole("heading", { name: "Frankfurt main" }).waitFor(slow)
  check(
    "name and ID: only the name is sent",
    JSON.stringify(state.posts.change.at(-1)) === JSON.stringify({ name: "Frankfurt main" }),
    JSON.stringify(state.posts.change.at(-1)),
  )

  // 11. Remove the servers, then the region.
  await dialog.getByRole("button", { name: "Remove node" }).click()
  const removeButton = alert.getByRole("button", { name: "Remove node" })
  check("remove server: disabled until the name is typed", await removeButton.isDisabled())
  await alert.getByLabel(/Type Frankfurt main/).fill("Frankfurt main")
  await removeButton.click()
  await alert.waitFor({ state: "detached", ...slow })
  const removed = page.getByRole("dialog", { name: "Frankfurt main removed" })
  await removed.getByText("pbh uninstall --remove-data", { exact: true }).waitFor(slow)
  check(
    "remove server: sent, and the uninstall command stays on screen",
    state.posts.remove.join() === "fra-1",
    state.posts.remove.join(),
  )
  await screen("13-removed")
  await removed.getByRole("button", { name: "Close" }).click()
  await dialog.waitFor({ state: "detached", ...slow })
  state.servers = []
  await card.getByText("No nodes yet").waitFor(slow)

  await card.getByRole("button", { name: "Rename region" }).click()
  await dialog.getByLabel("Name").fill("Lab bench")
  await dialog.getByRole("button", { name: "Rename", exact: true }).click()
  await card.getByRole("heading", { name: "Lab bench" }).waitFor(slow)
  check(
    "rename: only the name is sent, the ID stays",
    JSON.stringify(state.posts.rename.at(-1)) === '{"name":"Lab bench"}' && (await text(card)).includes("home-lab"),
    JSON.stringify(state.posts.rename),
  )
  await dialog.waitFor({ state: "detached" })

  state.inUse = true
  await card.getByRole("button", { name: "Remove", exact: true }).click()
  const removeRegion = alert.getByRole("button", { name: "Remove region" })
  await alert.getByLabel(/Type Lab bench/).fill("Lab bench")
  await removeRegion.click()
  await alert.getByText("Switch your workspace's regions away from this region first, then remove it.").waitFor(slow)
  check("remove region: a region in use shows the server's message", true)
  state.inUse = false
  await removeRegion.click()
  await alert.waitFor({ state: "detached" })
  await shown("Run your own nodes in a region you name").waitFor(slow)
  check(
    "remove region: sent, and the empty state returns",
    state.posts.deleteRegion.join() === "home-lab,home-lab",
    state.posts.deleteRegion.join(),
  )

  // 12. A code for somebody else's node is entered in Add node, never in Add region.
  await page.getByRole("button", { name: "Add region" }).first().click()
  check(
    "code: Add region does not ask for one",
    (await dialog.getByRole("button", { name: "Enter the code" }).count()) === 0,
  )
  await dialog.getByLabel("Name", { exact: true }).fill("Cabin")
  await dialog.getByRole("button", { name: "Create region" }).click()
  await dialog.waitFor({ state: "detached", ...slow })
  await page.locator('tr[data-region="cabin"]:visible').getByRole("link").click()
  await page.waitForURL("**/network/regions/cabin", slow)
  const enter = async () => {
    await card.getByRole("button", { name: "Add node" }).click()
    await dialog.getByRole("button", { name: "Enter the code" }).click()
    await dialog.getByRole("heading", { name: "Add node to Cabin" }).waitFor()
  }
  await screen("14-add-node")
  await enter()
  check("code: a region that is there is not asked for", (await dialog.getByLabel("ID", { exact: true }).count()) === 0)
  check(
    "code: the node's name and ID are suggested from the region of the page",
    (await dialog.getByLabel("Name", { exact: true }).inputValue()) === "Cabin 1" &&
      (await dialog.getByLabel("Node ID").inputValue()) === "1",
  )
  const go = dialog.getByRole("button", { name: "Add node" })
  check("code: a code is needed", await go.isDisabled())
  await dialog.getByLabel("Code").fill("BAD")
  await go.click()
  await dialog.getByText("This code does not work.").waitFor(slow)
  await dialog.getByLabel("Code").fill("GOOD-CODE")
  await screen("16-code")
  await go.click()
  await dialog.getByText("Somebody was faster.").waitFor(slow)
  await go.click()
  await dialog.waitFor({ state: "detached", ...slow })
  check(
    "code: the node goes into the region of the page",
    JSON.stringify(state.posts.code.at(-1)) === '{"code":"GOOD-CODE","region":"cabin","node_id":"1","name":"Cabin 1"}',
    JSON.stringify(state.posts.code),
  )
  await card.getByText("Cabin 1").first().waitFor(slow)
  await enter()
  await dialog.getByLabel("Code").fill("GOOD-CODE")
  await screen("17-code-second")
  await go.click()
  await dialog.waitFor({ state: "detached", ...slow })
  await card.locator("tbody tr:visible").nth(1).waitFor(slow)
  check(
    "code: the second node is suggested the next ID",
    state.servers.map((v) => v.id).join() === "cabin-1,cabin-2",
    state.servers.map((v) => v.id).join(),
  )

  // 13. Paperboat's own regions are not listed at all (the stub still serves them: Falkenstein, Helsinki).
  const pageText = await text(page.locator("body"))
  check(
    "managed regions: none of Paperboat's regions on the page",
    !/Falkenstein|Helsinki/.test(pageText),
    pageText.slice(0, 200),
  )
} catch (error) {
  // The call log under the message names the locator that was waited for.
  check("check ran to the end", false, String(error).split("\n").slice(0, 4).join(" "))
  if (page && process.env.SHOTS)
    await page.screenshot({ path: `${process.env.SHOTS}/regions-failure.png`, fullPage: true }).catch(() => {})
  if (state.unstubbed.size) console.log("unstubbed reads:", [...state.unstubbed].join(", "))
} finally {
  await browser?.close()
  next.kill("SIGTERM")
  api.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
