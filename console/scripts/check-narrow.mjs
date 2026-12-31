// Browser check of the domain list's state words, a node's ports, the log panel, the invitation buttons, the empty
// Services tab, "Copy an address or link" and "Scan a machine's network", at 380 px and 1440 px. Takes their pictures.
// Runs against scripts/pages-stub.mjs; what the stub lacks is answered here. Nothing real is read or changed.
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<folder>] node scripts/check-narrow.mjs
import { mkdirSync } from "node:fs"
import { complete, schemaOf } from "./pages-stub.mjs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })
let failed = 0
const pass = (step, ok, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const shot = async (page, name) => {
  if (!shots) return
  await page.waitForTimeout(500) // colours, sheets and popovers settle
  await page.screenshot({ path: `${shots}/${name}-${page.viewportSize().width}.png` })
}
const answer = (context, pattern, path, data, method = "get") =>
  context.route(pattern, (route) =>
    route.request().method() === method.toUpperCase()
      ? route.fulfill({ json: complete(schemaOf(path, method), { data }) })
      : route.fallback(),
  )
/** Whether all of what `locator` holds is drawn: neither cut by itself nor by a box around it. */
const whole = (locator) =>
  locator.evaluate((element) => {
    if (element.scrollWidth > element.clientWidth + 1 && getComputedStyle(element).display !== "inline") return false
    const box = element.getBoundingClientRect()
    for (let at = element.parentElement; at && at !== document.body; at = at.parentElement) {
      if (getComputedStyle(at).overflowX === "visible") continue
      const around = at.getBoundingClientRect()
      if (box.left < around.left - 1 || box.right > around.right + 1) return false
    }
    return true
  })
/** Opens search: its key does nothing until the header has hydrated, which is when the key's name is drawn. */
const openSearch = async (page) => {
  await page.waitForFunction(
    () =>
      /Mac|iPhone|iPad/.test(navigator.platform) ||
      [...document.querySelectorAll('button[aria-label="Search"] kbd')].some((key) => key.textContent === "Ctrl K"),
  )
  await page.keyboard.press("Control+k")
}
const sideways = (page) => page.evaluate(() => document.documentElement.scrollWidth > innerWidth)

async function domains(context, page, view) {
  await context.addCookies([{ name: "pb-dev-session", value: "waiting", url: origin }])
  await page.goto(`${origin}/network/domains`, { timeout: 90_000 })
  for (const words of ["Waiting for DNS", "DNS record points elsewhere"]) {
    const said = page.locator("#domains").getByText(words, { exact: true }).filter({ visible: true })
    await said.waitFor()
    pass(`${view}: “${words}” is whole`, await whole(said))
  }
  pass(`${view}: the domains page does not scroll sideways`, !(await sideways(page)))
  await page.locator("#domains").scrollIntoViewIfNeeded()
  await shot(page, "domains")
}

async function ports(context, page, view) {
  await context.addCookies([{ name: "pb-stub", value: "selfhost", url: origin }])
  const rule = (protocol, ports, use, state) => ({ protocol, ports, use, ...(state && { state }) })
  const rules = (state) => [
    rule("tcp", "7277", "pairing", state),
    rule("tcp", "443", "https", state),
    rule("udp", "443", "http3", state),
    rule("tcp", "80", "http", state),
    rule("tcp", "7272", "carrier", state && "closed"),
    rule("udp", "7273", "carrier", state),
    rule("tcp", "10000-59999", "tcp_tunnels", state),
    rule("udp", "10000-59999", "udp_tunnels", state),
    rule("tcp", "7274", "relay", state),
    rule("udp", "7274", "relay_address", state),
    rule("udp", "7275", "relay", state),
  ]
  await answer(context, /\/api\/v1\/selfhost\/ports/, "selfhost/ports", rules())
  await page.goto(`${origin}/network/regions/eu`, { timeout: 90_000 })
  await page.getByRole("button", { name: "Add node" }).first().click()
  const dialog = page.getByRole("dialog")
  const lines = dialog.locator("[data-protocol] dd")
  await lines.first().waitFor()
  const said = (await lines.allInnerTexts()).join(" | ")
  pass(
    `${view}: two lines of ports`,
    said === "80, 443, 7272, 7274, 7277, 10000-59999 | 443, 7273-7275, 10000-59999",
    said,
  )
  pass(`${view}: each is whole`, (await whole(lines.nth(0))) && (await whole(lines.nth(1))))
  await shot(page, "node-add-ports")
  await dialog.getByRole("button", { name: "What each port does" }).click()
  await dialog.locator("[data-port]").first().waitFor()
  await shot(page, "node-add-ports-open")
  await page.keyboard.press("Escape")

  await context.route(/\/api\/v1\/selfhost\/servers\?/, async (route) => {
    const response = await route.fetch()
    const body = await response.json()
    for (const server of body.data.items) server.ports = { ...server.ports, rules: rules("open"), firewall: "ufw" }
    await route.fulfill({ response, json: body })
  })
  await page.reload()
  await page.getByText("Frankfurt 1").first().click()
  const closed = page.getByRole("dialog").locator('[data-protocol="tcp"]')
  await closed.getByText("Closed: 7272").waitFor()
  pass(`${view}: a closed port shows while what each does is closed`, (await page.locator("[data-port]").count()) === 0)
  await closed.scrollIntoViewIfNeeded()
  await shot(page, "node-panel-closed-port")
}

const event = (id, over) => ({
  id,
  occurred_at: new Date().toISOString(),
  workspace: "personal:acc_0",
  area: "sessions",
  actor: { kind: "user", id: "acc_0" },
  result: "success",
  details: {},
  ...over,
})

async function logs(context, page, view) {
  const machine = { id: "m1", name: "homelab" }
  const items = [
    event("event_1", {
      action: "terminal.code_access_changed",
      phrase: "changed join-code access to",
      target: { kind: "terminal_session", id: "term_1", name: "nightly-build" },
      machine,
    }),
    event("event_2", {
      action: "domain.added",
      area: "network",
      phrase: "added the domain",
      target: { kind: "workspace_domain", id: "wsd_1", name: "example.test" },
    }),
    event("event_3", {
      action: "terminal.code_access_changed",
      phrase: "changed join-code access to",
      target: { kind: "terminal_session", id: "term_gone" },
    }),
  ]
  await answer(context, /\/api\/v1\/activity\?/, "activity", { items, retention_days: 30 })
  await page.goto(`${origin}/logs`, { timeout: 90_000 })
  const drawer = page.locator("[data-log-drawer]")
  const titles = [
    "Changed join-code access to nightly-build on homelab",
    "Added the domain example.test",
    "Changed join-code access to a terminal",
  ]
  for (const [index, title] of titles.entries()) {
    await page.locator(`[data-log-row="event_${index + 1}"] button`).click()
    await drawer.getByRole("heading", { name: title, exact: true }).waitFor()
    pass(`${view}: the panel says “${title}”`, await whole(drawer.getByRole("heading")))
    pass(
      `${view}: Copy JSON is a labelled button`,
      (await drawer.getByRole("button", { name: "Copy JSON" }).count()) === 1,
    )
    await shot(page, `log-activity-${index + 1}`)
    await page.keyboard.press("Escape")
    await drawer.waitFor({ state: "detached" })
  }
  await page.goto(`${origin}/logs?view=network`, { timeout: 90_000 })
  await page.locator("[data-log-row] button").first().click()
  await drawer.getByRole("button", { name: "Copy JSON" }).waitFor()
  pass(
    `${view}: the panel's bytes have an arrow each way`,
    (await drawer.getByRole("img", { name: /^(Up|Down)$/ }).count()) === 2,
  )
  await shot(page, "log-network")
  await page.keyboard.press("Escape")
  await drawer.waitFor({ state: "detached" })
  await shot(page, "log-network-list")
}

/** The pages with a name and its dot, and the usage table: pictures only, check-status-dots.mjs measures the dots. */
async function names(context, page, view) {
  for (const [name, path, seen, stub] of [
    ["machine", "/machines/m1", "homelab"],
    ["machines", "/", "homelab"],
    ["tunnel", "/tunnels/tunnel_t1", "grafana"],
    ["files", "/files", "homelab"],
    ["region", "/network/regions/eu", "Frankfurt 1", "selfhost"],
    ["usage", "/usage", "By machine"],
  ]) {
    await context.clearCookies({ name: "pb-stub" })
    if (stub) await context.addCookies([{ name: "pb-stub", value: stub, url: origin }])
    await page.goto(origin + path, { timeout: 90_000 })
    await page.getByText(seen).filter({ visible: true }).first().waitFor()
    await page.waitForTimeout(1_000)
    await shot(page, `page-${name}`)
  }
  pass(`${view}: the pages with a dot and the usage page are drawn`, true)
}

async function invitations(context, page, view) {
  await context.addCookies([{ name: "pb-workspace", value: "acme", url: origin }])
  await page.goto(`${origin}/team`, { timeout: 90_000 })
  await page
    .getByRole("tab", { name: /^Invitations/ })
    .filter({ visible: true })
    .click()
  const revoke = page.getByRole("button", { name: "Revoke" }).filter({ visible: true }).first()
  const resend = page
    .getByRole("button", { name: /^(Resend|New link)$/ })
    .filter({ visible: true })
    .first()
  await revoke.waitFor()
  const [a, b] = [await resend.boundingBox(), await revoke.boundingBox()]
  const gap = b.x - (a.x + a.width)
  pass(`${view}: the two buttons are apart`, gap >= 6, `${gap}px`)
  await shot(page, "team-invitations")
}

async function services(context, page, view) {
  await context.addCookies([{ name: "pb-dev-session", value: "empty", url: origin }])
  const top = async (url, title) => {
    await page.goto(origin + url, { timeout: 90_000 })
    await page.getByText(title).filter({ visible: true }).first().waitFor()
    await page.waitForTimeout(1_000)
    return (await page.locator("[data-slot=empty]").filter({ visible: true }).first().boundingBox()).y
  }
  const machines = await top("/", "Add your first machine")
  await shot(page, "empty-machines")
  const found = await top("/?tab=services", "No services yet")
  for (const [what, locator] of [
    ["search field", page.getByPlaceholder("Search services")],
    ["Filter button", page.getByRole("button", { name: "Filter", exact: true })],
    ["New service button", page.getByRole("button", { name: "New service" })],
    ["table header", page.getByRole("columnheader", { name: /^Service/ })],
  ])
    pass(`${view}: the empty Services tab keeps the ${what}`, (await locator.filter({ visible: true }).count()) >= 1)
  pass(
    `${view}: its empty state is where the Machines tab's is`,
    Math.abs(found - machines) <= 1,
    `${machines} ${found}`,
  )
  await shot(page, "empty-services")
}

const service = (id, name, over) => ({
  id,
  name,
  fqdn: `${name}.homelab.boats.test`,
  scope: "machine",
  machine_id: "m1",
  machine_alias: "homelab",
  ports_checking: false,
  can_manage: true,
  can_maintain: true,
  reachable_by_you: true,
  created_by: { id: "acc_0", display_name: "Ana Kovač" },
  created_at: "2026-01-01T00:00:00Z",
  ...over,
})

async function search(context, page, view) {
  const published = [
    service("svc_nas", "nas", { kind: "host", target: "192.168.31.30", address: "127.100.128.7", ports: [22] }),
    service("svc_web", "jellyfin", { kind: "port", port: 8096 }),
    service("svc_office", "office", { kind: "subnet", target: "192.168.31.0/24" }),
  ]
  await answer(context, /\/api\/v1\/services\?/, "services", {
    items: published,
    total: published.length,
    pagination: { limit: 50, offset: 0, total: published.length, next_offset: null },
  })
  await answer(context, /\/api\/v1\/search\?/, "search", {
    failed: [],
    groups: [
      {
        type: "machine",
        more: false,
        items: [
          { id: "m1", name: "homelab", address: "127.100.1.1", online: true },
          { id: "m5", name: "Pixel 9", online: true },
        ],
      },
      {
        type: "port_name",
        more: false,
        items: published.map(({ id, name }) => ({ id, name, detail: "homelab", machine_id: "m1" })),
      },
    ],
  })
  await page.goto(origin + "/", { timeout: 90_000 })
  await page.getByText("homelab").filter({ visible: true }).first().waitFor()
  const options = page.getByRole("option")
  await openSearch(page)
  await page.keyboard.type("copy an address")
  await page.getByRole("option", { name: /^Copy an address/ }).click()
  await options.filter({ hasText: "App IP 100.127.128.7" }).waitFor()
  await options.filter({ hasText: /8096/ }).first().waitFor()
  const rows = (await options.allInnerTexts()).map((text) => text.replace(/\s+/g, " "))
  const has = (words) => rows.some((row) => row.includes(words))
  for (const words of [
    "Address nas.homelab.boats.test",
    "Computer IP 127.100.128.7",
    "App IP 100.127.128.7",
    "Address jellyfin.homelab.boats.test",
  ])
    pass(`${view}: copy lists ${words}`, has(words), rows.join(" / "))
  pass(`${view}: a port's IPs carry the port`, rows.filter((row) => /IP [\d.]+:8096/.test(row)).length === 2)
  pass(`${view}: a phone is not listed`, !has("Pixel"))
  pass(`${view}: a network has no address`, !has("office"))
  await shot(page, "search-copy")
  await page.keyboard.press("Escape")
  await page.keyboard.press("Escape")

  await openSearch(page)
  await page.keyboard.type("pix")
  const icon = (name) => options.filter({ hasText: name }).first().locator("svg").first().innerHTML()
  await options.filter({ hasText: "Pixel 9" }).waitFor()
  await page.waitForTimeout(1_000) // the phones are read with the box
  pass(
    `${view}: a phone is found, with another icon than a computer`,
    (await icon("Pixel 9")) !== (await icon("homelab")),
  )
  await shot(page, "search-phone")
  await page.keyboard.press("Escape")
}

async function scan(context, page, view) {
  await context.route(/\/api\/v1\/machines\/m1\/discover$/, (route) => route.fulfill({ status: 202, json: {} }))
  await answer(context, /\/api\/v1\/machines\/m1\/discovered/, "machines/m1/discovered", {
    state: "pending",
    items: [],
  })
  await page.goto(origin + "/", { timeout: 90_000 })
  await page.getByText("homelab").filter({ visible: true }).first().waitFor()
  await openSearch(page)
  await page.keyboard.type("scan a")
  const action = page.getByRole("option", { name: /^Scan a machine/ })
  await action.waitFor()
  pass(`${view}: the action's label has no “…”`, !(await action.innerText()).includes("…"))
  const asked = page.waitForRequest(
    (request) => request.method() === "POST" && request.url().endsWith("/machines/m1/discover"),
    { timeout: 30_000 },
  )
  await action.click()
  await page.getByRole("option", { name: /homelab/ }).click()
  await asked
  pass(`${view}: choosing the machine starts the scan`, true)
  await page.getByRole("dialog").getByRole("button", { name: "Scanning…" }).waitFor()
  await shot(page, "scan")
}

const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
const views = {
  1440: { viewport: { width: 1440, height: 900 } },
  380: { viewport: { width: 380, height: 844 }, hasTouch: true, isMobile: true },
}
for (const [view, device] of Object.entries(views))
  for (const run of [domains, ports, logs, invitations, services, search, scan, names]) {
    const context = await browser.newContext({ ...device, colorScheme: "light", reducedMotion: "reduce" })
    await context.addCookies([
      { name: "pb-dev-session", value: "rows", url: origin },
      { name: "pb-workspace", value: "personal", url: origin },
    ])
    const page = await context.newPage()
    page.setDefaultTimeout(30_000)
    page.on("pageerror", (error) => pass("no page error", false, error.message.slice(0, 160)))
    try {
      await run(context, page, view)
    } catch (error) {
      pass(`${view}: ${run.name} finished`, false, String(error.message).split("\n").slice(0, 3).join(" | "))
      await shot(page, `failed-${run.name}`)
    }
    await context.close()
  }
await browser.close()
process.exit(failed ? 1 : 0)
