// Browser check for Network > Regions > Routing > Tunnels > Change: switching between Paperboat's regions and your own (one region, and a
// backup region if you like) while tunnels run. The server API is stubbed (no account or server needed), so the check shows what the
// dialog does with the 409 `tunnels_running` answer and the three follow-ups: the refusal lists what runs by name, "Stop these and
// switch" stays disabled until "switch regions" is typed, confirming stops each before asking again, and the dialog then shows the
// cutover view with each hostname's DNS state. Then an outage: one region down, with and without a backup. Users see regions only.
//   ORIGIN=<console origin, e.g. http://localhost:3199> CHROME=<Chromium> [PW_MODULE=<playwright-core index.mjs>] node check-edge-switch.mjs
// The console only needs any session cookie (proxy.ts); every /api/v1 call is answered here.
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { ORIGIN: origin, CHROME } = process.env
if (!origin || !CHROME) throw new Error("ORIGIN and CHROME are required; see the header of check-edge-switch.mjs")

let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}

const now = "2026-11-18T12:00:00Z"
const region = (id, name) => ({ id, name, status: "ready" })
// Own regions: display names differ from the IDs the pair and the servers carry.
const regions = () => [
  { id: "home", name: "Main site", node_prefix: "home", machines: 1, ready: state.down === "none" ? 1 : 0 },
  { id: "lab", name: "Backup site", node_prefix: "lab", machines: 1, ready: state.down === "both" ? 0 : 1 },
]
const ownPair = () => ({
  kind: "self_hosted",
  automatic: false,
  primary: { id: "home", name: "home", status: state.down === "none" ? "ready" : "unavailable" },
  ...(state.backup && { fallback: { id: "lab", name: "lab", status: "ready" } }),
})
const state = {
  kind: "managed",
  live: [
    { id: "tunnel_p1", name: "calm-otter-41", temporary: true },
    { id: "tn1", name: "api tunnel" },
  ],
  newAddresses: [
    {
      id: "tn_game",
      name: "game server",
      protocol: "udp",
      old_region: "fsn1",
      new_region: "home",
      old_address: "fsn1.example.test:25565",
    },
    {
      id: "tn_db",
      name: "postgres",
      protocol: "tcp",
      old_region: "fsn1",
      new_region: "home",
      old_address: "fsn1.example.test:5432",
    },
  ],
  needDomain: [{ id: "tn1", name: "api tunnel" }],
  notServed: [{ id: "tn_out", name: "personal box" }],
  domainError: "",
  stopped: [],
  asked: 0,
  previewed: 0,
  saved: undefined,
  down: "none", // or "home": the first own region
  backup: true,
}
const tunnel = (desired) => ({
  schema: "paperboat.tunnel/v1",
  kind: "tunnel",
  id: "tn1",
  account_id: "user",
  name: "api tunnel",
  desired_state: desired,
  access_mode: "public",
  etag: '"1"',
  generation: 1,
  stable_endpoint: "https://api.example.test",
  stable_endpoint_id: "e1",
  created_by_host_id: "m1",
  created_by_actor_id: "u",
  summary_code: "pending",
  created_at: now,
  updated_at: now,
})
const ok = (route, data, status = 200) =>
  route.fulfill({ status, contentType: "application/json", body: JSON.stringify({ data }) })

const browser = await chromium.launch({ executablePath: CHROME })
const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
await context.addCookies([{ name: "pb-dev-session", value: "x", url: origin }])
const page = await context.newPage()
const reads = []
if (process.env.DEBUG)
  page.on("console", (message) => console.log(`[browser ${message.type()}]`, message.text().slice(0, 300)))
await context.route("**/api/v1/**", async (route) => {
  const request = route.request()
  const url = new URL(request.url())
  const path = url.pathname.replace("/api/v1/", "")
  const method = request.method()
  if (path === "edges/pair" && method === "GET")
    return ok(
      route,
      state.kind === "managed"
        ? {
            kind: "managed",
            automatic: true,
            primary: region("fsn1", "Falkenstein"),
            fallback: region("hel1", "Helsinki"),
          }
        : ownPair(),
    )
  if (path === "edges/pair/preview" && method === "POST") {
    state.previewed++
    if (state.domainError)
      return route.fulfill({
        status: 409,
        contentType: "application/json",
        body: JSON.stringify({
          error: {
            code: "tunnel_domain_required",
            message: state.domainError,
            repair_action: "configure_tunnel_domain_or_pool",
          },
        }),
      })
    return ok(route, { new_addresses: state.newAddresses, need_domain: state.needDomain, not_served: state.notServed })
  }
  if (path === "edges/pair" && method === "PUT") {
    state.asked++
    state.saved = request.postData()
    if (state.stopped.length < state.live.length)
      return route.fulfill({
        status: 409,
        contentType: "application/json",
        body: JSON.stringify({
          error: {
            code: "tunnels_running",
            message: "Stop this workspace's running tunnels first.",
            details: { count: state.live.length, items: state.live },
          },
        }),
      })
    state.kind = "self_hosted"
    return ok(route, {
      ...ownPair(),
      new_addresses: [
        { ...state.newAddresses[0], new_address: "home.apps.example.test:25565" },
        { ...state.newAddresses[1], new_address: "home.apps.example.test:5432" },
      ],
      need_domain: state.needDomain,
      not_served: state.notServed,
    })
  }
  if (path === "workspaces")
    return ok(route, {
      items: [
        { id: "personal", name: "Personal", kind: "personal", role: "owner", default_access: { tunnels: "public" } },
      ],
    })
  if (path === "relays") return ok(route, { items: [region("fsn1", "Falkenstein")], observed_at: now })
  if (path === "edges")
    return ok(route, { items: [region("fsn1", "Falkenstein"), region("hel1", "Helsinki")], observed_at: now })
  if (path === "selfhost/regions" && method === "GET") return ok(route, regions())
  if (path.startsWith("selfhost/pools/"))
    return ok(route, { mode: path.endsWith("tunnel") ? "managed-only" : "mixed", installation_ids: [] })
  if (path === "tunnels/tunnel_p1" && method === "GET")
    return route.fulfill({
      status: 200,
      headers: { etag: '"1"' },
      contentType: "application/json",
      body: JSON.stringify({ data: tunnel("active") }),
    })
  if (path === "tunnels/tunnel_p1" && method === "DELETE") {
    state.stopped.push("temporary")
    return ok(route, tunnel("deleted"))
  }
  if (path === "tunnels/tn1" && method === "GET")
    return ok(route, tunnel(state.stopped.includes("tunnel") ? "paused" : "active"))
  if (path === "tunnels/tn1/pause") {
    state.stopped.push("tunnel")
    return ok(route, tunnel("paused"))
  }
  if (path === "tunnels") return ok(route, { items: [tunnel("paused")], total: 1 })
  if (path === "tunnels/tn1/domains")
    return ok(route, {
      items: [
        {
          schema: "paperboat.tunnel/v1",
          kind: "domain_binding",
          id: "d1",
          account_id: "user",
          tunnel_id: "tn1",
          hostname: "api.myapp.example.test",
          route_id: "r1",
          state: state.kind === "managed" ? "ready" : "waiting_dns",
          match_type: "exact",
          dns: { target: "198.51.100.7" },
          certificate: { state: "pending" },
          generation: 2,
          etag: '"2"',
        },
      ],
      total: 1,
    })
  reads.push(`${method} ${path}`)
  return ok(route, { items: [], total: 0 })
})

try {
  await page.goto(`${origin}/network/regions`, { waitUntil: "networkidle" })
  await page.getByRole("button", { name: "Change" }).first().click()
  const dialog = page.getByRole("dialog")
  await dialog.getByRole("heading", { name: "Tunnels", exact: true }).waitFor()
  log(true, "Tunnels > Change opens on the Network page")
  log(
    (await page.getByText(/Falkenstein|Helsinki/).count()) === 0,
    "none of Paperboat's regions is named on the page or in the dialog",
  )
  log((await page.getByRole("columnheader", { name: "Operator" }).count()) === 0, "no Operator column: regions only")
  log((await page.getByText("fsn1.example.test").count()) === 0, "no Paperboat endpoint host on the page")

  // Pick two of the workspace's own servers.
  const save = dialog.getByRole("button", { name: "Save" })
  // Your own nodes: Automatic (closest) is the default; picking by hand still allows one region and an optional backup.
  await dialog.getByRole("button", { name: "My nodes" }).click()
  log(
    await dialog.getByRole("button", { name: /^Region: Automatic \(closest\)/ }).isVisible(),
    "Automatic (closest) is the default for own nodes",
  )
  const pick = async (choice, option) => {
    await dialog.getByRole("button", { name: choice }).click()
    await page.getByRole("menuitemradio", { name: option }).click()
  }
  await pick(/^Region:/, /Main site/)
  await pick(/^Backup region, optional:/, /No backup/)
  log(await save.isEnabled(), "one region is enough to save")
  log(
    await dialog.getByText("With one region, your tunnels are offline while it is down.").isVisible(),
    "says what one region means",
  )
  await pick(/^Backup region, optional:/, /Backup site/)
  log(await dialog.getByText(/Both regions serve your tunnels/).isVisible(), "with a backup region both serve")
  await dialog.getByRole("list", { name: "Tunnels that get a new address" }).waitFor()
  log(state.previewed > 0, "preview is called when switching between global and own nodes")
  log(
    await dialog
      .getByText("TCP and UDP tunnels get a new address, and a new port when the number is taken.")
      .isVisible(),
    "says TCP and UDP tunnels get a new address, and a new port when taken",
  )
  log(
    await dialog
      .getByRole("list", { name: "Web tunnels that need your own domain" })
      .getByText("api tunnel")
      .isVisible(),
    "lists web tunnels that need their own domain",
  )
  log(
    (await dialog.getByRole("list", { name: "Stop answering" }).getByText("personal box").isVisible()) &&
      (await dialog.getByText("These tunnels run outside this workspace.").isVisible()),
    "lists tunnels that stop answering because they run outside this workspace",
  )
  if (process.env.SHOT_PREVIEW) await page.screenshot({ path: process.env.SHOT_PREVIEW })
  // Refused when own nodes lack a ready domain: shows server message + link to Domains and disables Save.
  state.domainError =
    "TCP and UDP tunnels on your own nodes need the DNS record of home.apps.example.test. " +
    "Set it as the Domains page shows, then try again."
  await pick(/^Backup region, optional:/, /No backup/)
  await dialog.getByText(state.domainError).waitFor()
  log(
    (await dialog.getByRole("link", { name: "Open Domains" }).getAttribute("href")) === "/network/domains#domains" &&
      (await save.isDisabled()),
    "missing domain refusal shows server message, Open Domains link, and disables Save",
  )
  if (process.env.SHOT_DOMAIN_REFUSAL) await page.screenshot({ path: process.env.SHOT_DOMAIN_REFUSAL })
  state.domainError = ""
  await pick(/^Backup region, optional:/, /Backup site/)
  await dialog.getByRole("list", { name: "Tunnels that get a new address" }).waitFor()
  await dialog.getByRole("button", { name: "Save" }).click()

  await dialog.getByText("have to stop before you switch").waitFor()
  const list = dialog.getByRole("list", { name: "Running on the current regions" })
  const items = (await list.locator("li").allInnerTexts()).map((text) => text.replace(/\s+/g, " "))
  log(
    items.length === 2 && items.some((t) => t.includes("calm-otter-41") && t.includes("ends")),
    "the temporary tunnel named, and said to end",
    items[0],
  )
  log(
    items.some((t) => t.includes("api tunnel") && t.includes("is paused")),
    "tunnel named, and said to pause",
  )

  const confirm = dialog.getByRole("button", { name: "Stop these and switch" })
  log(await confirm.isDisabled(), "Stop these and switch is disabled until the confirmation is typed")
  await dialog.getByLabel(/Type switch regions/).fill("switch region")
  log(await confirm.isDisabled(), "a partly typed confirmation does not enable it")
  await dialog.getByLabel(/Type switch regions/).fill("switch regions")
  log(await confirm.isEnabled(), "the typed confirmation enables it")
  await page.screenshot({ path: process.env.SHOT_REFUSAL ?? "/tmp/edge-switch-refusal.png" })
  await confirm.click()

  await page.getByRole("heading", { name: "Regions changed" }).waitFor()
  log(
    state.stopped.slice().sort().join() === "temporary,tunnel",
    "temporary tunnel ended and tunnel paused before the switch",
    state.stopped.join(),
  )
  const cutover = dialog.getByRole("list", { name: "Domains on the new regions" })
  await cutover.waitFor()
  const row = (await cutover.locator("li").first().innerText()).replace(/\s+/g, " ")
  log(
    row.includes("api.myapp.example.test") && row.includes("api tunnel") && row.includes("Waiting for DNS"),
    "each hostname shows its DNS state",
    row,
  )
  log(
    await dialog.getByText(/Resume the paused tunnels and create the ended ones again/).isVisible(),
    "tells to resume the paused and create the ended again",
  )
  const newAddrs = dialog.getByRole("list", { name: "New tunnel addresses" })
  await newAddrs.waitFor()
  const newAddrsText = await newAddrs.innerText()
  log(
    newAddrsText.includes("home.apps.example.test:25565") && newAddrsText.includes("home.apps.example.test:5432"),
    "shows new addresses after the switch",
    newAddrsText.replace(/\s+/g, " "),
  )
  log(await dialog.getByText(/tunnels need your own domain/).isVisible(), "tells that own servers need your own domain")
  log(await dialog.getByText(/Your DNS records stay the same/).isVisible(), "says DNS records stay the same")
  await page.screenshot({ path: process.env.SHOT_DONE ?? "/tmp/edge-switch-done.png" })
  log(
    state.saved === JSON.stringify({ kind: "self_hosted", primary_region: "home", fallback_region: "lab" }),
    "the pair is saved as kind and two region ids",
    state.saved,
  )
  await dialog.getByRole("button", { name: "Done" }).click()
  await dialog.waitFor({ state: "detached" })
  log(true, "Done closes the dialog")

  log(
    await page.getByText("Served from Main site and Backup site").isVisible(),
    "Routing names the two regions the workspace is served from",
  )

  // The first region stops answering: with a backup the tunnels go on, without one they are offline, and the page says so.
  state.down = "home"
  await page.reload({ waitUntil: "networkidle" })
  const outage = page.locator("[data-outage]")
  // The page first shows what the server rendered (the stub's regions), then reads them again here.
  await outage
    .filter({ hasText: /Backup site/ })
    .waitFor({ timeout: 30_000 })
    .catch(() => {})
  log(
    /Backup site/.test(await outage.innerText()),
    "one region down: says that the backup serves",
    await outage.innerText(),
  )
  state.backup = false
  await page.reload({ waitUntil: "networkidle" })
  await outage
    .filter({ hasText: /^Main site/ })
    .waitFor({ timeout: 30_000 })
    .catch(() => {})
  log(
    /Main site/.test(await outage.innerText()) && !/Backup site/.test(await outage.innerText()),
    "one region down and no backup: says so",
    await outage.innerText(),
  )
} catch (error) {
  log(false, "check ran to the end", String(error).split("\n")[0])
  await page.screenshot({ path: "/tmp/edge-switch-failure.png" }).catch(() => {})
  if (reads.length) console.log("unstubbed reads:", [...new Set(reads)].join(", "))
}
await browser.close()
process.exit(failed ? 1 : 0)
