// Browser check of the token form, a recipe's token after creating and rotating it (one line), the vault picker with many
// vaults, the ssh commands of a published network, the services table, deleted recordings, the list of people that saves each change at once, the Activity page, and a failure toast. Takes their pictures. Runs against
// tools/pages-stub.mjs; what the stub lacks is answered here. Nothing real is read or changed.
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [SHOTS=<folder>] node tools/check-one-line.mjs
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

const token = `pbr_abcdefghij_${"k234567".repeat(8).slice(0, 52)}`
const apiToken = `pbt_${"m234567".repeat(10).slice(0, 60)}`
const reference = "support_0123abcd-0123-4123-8123-0123456789ab"
const vaults = Array.from({ length: 120 }, (_, i) => `vault-${String(i + 1).padStart(3, "0")}`)

/** In place of the browser's encryption worker. */
function vaultWorker(token) {
  const replies = {
    unlock: () => ({}),
    "record-names": () => ({ names: [{ name: "API_TOKEN" }] }),
    "recipe-token": () => ({ id: "abcdefghij", token, auth: "YXV0aA==", public_key: "cHVibGlj" }),
  }
  self.onmessage = ({ data: { id, request } }) => {
    const reply = replies[JSON.parse(request).action]
    self.postMessage({ id, reply: JSON.stringify(reply ? { data: reply() } : { error: "Not stubbed." }) })
  }
}

const json = (route, path, method, data) =>
  route.fulfill({ json: complete(schemaOf(path, method), { data }), headers: { etag: '"1"' } })
const refuse = (route, status, error) =>
  route.fulfill({ status, json: { error: { support_reference: reference, ...error } } })
const recipe = {
  id: "rcp_ci",
  name: "ci",
  workspace: "personal",
  revision: 1,
  token: "pbr_abcdefghij_…",
  source: '{\n  "tags": ["ci"]\n}\n',
  recipe: {},
  machines: 0,
  public_key: "cHVibGlj",
}

/**
 * Opens a page and waits until it is live. The server's first HTML can show a copy of the page that takes no input
 * (WithSession's shell): a click there does nothing and typed text is lost when the page replaces it.
 */
async function visit(page, path) {
  await page.goto(`${origin}${path}`, { timeout: 90_000 })
  await page.waitForFunction(
    () =>
      !document.querySelector(".shell-delay") &&
      [...document.querySelectorAll("button, input")]
        .filter((element) => element.checkVisibility())
        .every((element) => Object.keys(element).some((key) => key.startsWith("__reactProps"))),
    undefined,
    { timeout: 90_000 },
  )
}

async function open(browser, device, me) {
  const context = await browser.newContext({ ...device, colorScheme: "light", reducedMotion: "reduce" })
  await context.addCookies([
    { name: "pb-dev-session", value: "rows", url: origin },
    { name: "pb-workspace", value: "personal", url: origin },
  ])
  await context.route("**/environment-vault/worker.js*", (route) =>
    route.fulfill({ contentType: "text/javascript", body: `(${vaultWorker})(${JSON.stringify(token)})` }),
  )
  const answer = (pattern, method, path, data) =>
    context.route(pattern, (route) =>
      route.request().method() === method ? json(route, path, method.toLowerCase(), data()) : route.fallback(),
    )
  await answer(/\/api\/v1\/environment-vault(\?|$)/, "GET", "environment-vault", () => ({
    issuer: "https://api.example.test",
    vault: {
      issuer: "https://api.example.test",
      account_id: me.id,
      generation: 1,
      document_id: `sha256:${"0".repeat(64)}`,
      envelope: "sealed",
    },
  }))
  await answer(/\/api\/v1\/environment\/grants/, "GET", "environment/grants", () => ({ grants: [] }))
  await answer(/\/api\/v1\/environment\/records/, "GET", "environment/records", () => ({
    items: [
      {
        workspace_id: "personal",
        owner_kind: "personal",
        owner_id: me.id,
        machine_id: "",
        record_id: "rec_1",
        sequence: 1,
        key_epoch: 1,
        revision: 1,
      },
    ],
  }))
  await answer(/\/workspaces\/personal\/env-vaults(\?|$)/, "GET", "workspaces/personal/env-vaults", () => ({
    vaults: vaults.map((name) => ({ name, key_epoch: 1, revision: 1, wraps: [], recipes: [] })),
  }))
  await answer(/\/workspaces\/personal\/recipes\/ci(\?|$)/, "GET", "workspaces/personal/recipes/ci", () => ({
    recipe,
    machines: [],
  }))
  await answer(/\/workspaces\/personal\/recipes$/, "POST", "workspaces/personal/recipes", () => ({ recipe }))
  await context.route(/\/workspaces\/personal\/recipes\/ci\/rotate$/, (route) =>
    route.request().postDataJSON().confirm
      ? json(route, "workspaces/personal/recipes/ci/rotate", "post", { recipe })
      : refuse(route, 409, {
          code: "confirmation_required",
          message: "Confirm this.",
          details: { confirm: "a1b2", impact: { machines: [] } },
        }),
  )
  await answer(/\/workspaces\/personal\/api-tokens$/, "POST", "workspaces/personal/api-tokens", () => ({
    secret: apiToken,
  }))
  const page = await context.newPage()
  page.setDefaultTimeout(30_000)
  page.on("pageerror", (error) => pass("no page error", false, error.message.slice(0, 160)))
  return { context, page }
}

const shot = async (page, name) => {
  if (!shots) return
  await page.waitForTimeout(500) // colours and popovers settle
  await page.screenshot({ path: `${shots}/${name}.png`, fullPage: true })
}
/** Whether what `locator` holds is on one line. */
const oneLine = (locator) =>
  locator.evaluate((element) => element.getClientRects().length > 0 && element.offsetHeight < 30)
const posted = (page, method, path) =>
  page.waitForRequest((request) => request.method() === method && path.test(new URL(request.url()).pathname))

/** Fills the token form up to Limited with one area and one machine action. */
async function limited(page) {
  await visit(page, "/access/tokens/new")
  await page.locator("#token-name:visible").fill("ci-runner")
  await page.getByRole("button", { name: "Limited", exact: true }).click()
  await page
    .getByRole("group", { name: "Machines", exact: true })
    .getByRole("button", { name: "Read", exact: true })
    .click()
}
const create = async (page) => {
  const [request] = await Promise.all([
    posted(page, "POST", /\/api-tokens$/),
    page.getByRole("button", { name: "Create token" }).click(),
  ])
  await page.locator("[data-secret]").waitFor()
  return request.postDataJSON()
}
const machines = (page) => page.getByRole("button", { name: /^Machines / })
// Not the role "option": the Expires select has options too.
const rows = (page) => page.locator("[data-slot=command-item]")

async function tokens(page, view) {
  await visit(page, "/access/tokens/new")
  await page.locator("#token-name:visible").fill("ci-runner")
  await page.getByRole("button", { name: "Full access", exact: true }).click()
  pass(`${view}: Full access has no Machines row`, (await machines(page).count()) === 0)
  await shot(page, `token-new-full-${view}`)
  const full = await create(page)
  pass(`${view}: Full access sends no limits`, !full.scope && !full.permissions, JSON.stringify(full))
  await shot(page, `token-created-${view}`)

  await limited(page)
  pass(`${view}: without a machine action there is no Machines row`, (await machines(page).count()) === 0)
  await page.getByRole("checkbox", { name: "Terminal", exact: true }).click()
  pass(`${view}: with one it reads All machines`, (await machines(page).innerText()).trim() === "All machines")
  const every = page.getByRole("checkbox", { name: "Select all" })
  pass(`${view}: with some actions ticked, Select all is not`, (await every.getAttribute("aria-checked")) === "false")
  const pick = async () => {
    await machines(page).click()
    await rows(page).first().click() // a tag
    await rows(page).nth(1).click() // a machine
    await page.keyboard.press("Escape")
  }
  await pick()
  await shot(page, `token-new-limited-${view}`)
  const chips = page.getByRole("button", { name: /^Remove / })
  pass(`${view}: the two chosen are chips`, (await chips.count()) === 2)
  await chips.first().click()
  await chips.first().click()
  pass(`${view}: removing all reads All machines`, (await machines(page).innerText()).trim() === "All machines")
  const all = await create(page)
  pass(`${view}: all machines is sent as machine:*`, all.scope[0].dst.join() === "machine:*", JSON.stringify(all))

  await limited(page)
  await page.getByRole("checkbox", { name: "Terminal", exact: true }).click()
  await pick()
  const some = await create(page)
  pass(
    `${view}: the chosen ones are sent as they are`,
    some.scope[0].dst.length === 2 &&
      some.scope[0].dst[0].startsWith("tag:") &&
      /^machine:[\w-]+$/.test(some.scope[0].dst[1]),
    JSON.stringify(some),
  )
}

async function recipes(page, view) {
  await visit(page, "/recipes/new")
  await page.locator("#recipe-name:visible").fill("ci")
  await page.locator("#recipe-file:visible").fill(recipe.source)
  await page.getByRole("button", { name: "Create recipe" }).click()
  const secret = page.locator("[data-secret]")
  await secret.waitFor()
  pass(`${view}: the recipe's token is on one line`, await oneLine(secret))
  const [card, main] = await Promise.all([
    secret.evaluate((element) => element.closest(".bg-muted").getBoundingClientRect().width),
    page
      .locator("main")
      .last()
      .evaluate((element) => element.clientWidth),
  ])
  pass(`${view}: the created recipe fills the page`, card > main - 80, `${card} of ${main}`)
  await shot(page, `recipe-created-${view}`)

  await visit(page, "/recipes/ci")
  await page.getByRole("button", { name: "Rotate token" }).first().click()
  const dialog = page.locator("[role=dialog], [role=alertdialog]")
  await dialog.locator("input").fill("a1b2")
  await dialog.getByRole("button", { name: "Rotate token" }).click()
  await dialog.locator("[data-secret]").waitFor()
  pass(`${view}: the token in the dialog is on one line`, await oneLine(dialog.locator("[data-secret]")))
  await shot(page, `token-dialog-${view}`)
}

async function vaultPicker(page, view) {
  await visit(page, "/environment")
  await page.getByLabel("Environment password").fill("anything at all here")
  await page.getByRole("button", { name: "Unlock" }).click()
  await page
    .getByRole("button", { name: /^Actions for / })
    .first()
    .click()
  await page.getByRole("menuitem", { name: /Copy or move/ }).click()
  const dialog = page.getByRole("dialog")
  await dialog.getByRole("button", { name: "Vault", exact: true }).click()
  await dialog.getByRole("button", { name: "Choose vault" }).click()
  await rows(page).first().waitFor()
  pass(`${view}: every vault is in one list`, (await rows(page).count()) === vaults.length)
  await shot(page, `vault-picker-${view}`)
  await page.getByPlaceholder("Search vaults").fill("vault-117")
  // The search is the usual loose one: the vault typed comes first.
  await rows(page).filter({ hasText: "vault-117" }).waitFor()
  pass(`${view}: typing finds a vault`, (await rows(page).first().innerText()).trim() === "vault-117")
  await page.keyboard.press("Enter")
  pass(`${view}: the field names it`, (await dialog.getByRole("button", { name: "vault-117" }).count()) === 1)
}

async function people(context, page, view) {
  await visit(page, "/tunnels/tunnel_p1")
  const access = page.getByRole("button", { name: /^Who can open it/ })
  await access.click()
  await page.getByRole("menuitemradio", { name: /People I choose/ }).click()
  const list = page.locator("[data-viewer-access]")
  const field = list.getByRole("textbox")
  const sent = []
  page.on("request", (request) => {
    if (request.method() === "PUT" && request.url().includes("/browser-access/")) sent.push(request.postDataJSON())
  })
  // A slow save: the second address is typed while the first is on its way.
  const slow = async (route) => {
    if (route.request().method() === "PUT") await new Promise((done) => setTimeout(done, 1_500))
    await route.fallback()
  }
  await context.route(/\/browser-access\/policies\//, slow)
  await field.fill("ana@example.test")
  await field.press("Enter")
  await field.pressSequentially("ben@example.test")
  await field.press("Enter")
  await list.getByRole("button", { name: "Remove ben@example.test" }).waitFor()
  pass(
    `${view}: two addresses typed quickly are both saved`,
    sent.length === 2 &&
      sent[1].allowed_emails.join() === "ana@example.test,ben@example.test" &&
      sent[1].expected_generation === sent[0].expected_generation + 1,
    JSON.stringify(sent),
  )
  await page.waitForFunction(() => document.querySelector("[data-viewer-access] input").value === "")
  pass(`${view}: the field is empty once saved`, true)
  pass(`${view}: there is no Save button`, (await list.getByRole("button", { name: /^Sav/ }).count()) === 0)
  await context.unroute(/\/browser-access\/policies\//, slow)
  await shot(page, `people-${view}`)

  const no = (route) =>
    route.request().method() === "PUT"
      ? refuse(route, 500, { code: "internal_error", message: "The server could not save it." })
      : route.fallback()
  await context.route(/\/browser-access\/policies\//, no)
  await field.fill("cara@example.test")
  await field.press("Enter")
  await list.getByRole("alert").waitFor()
  pass(`${view}: a refused address stays in the field`, (await field.inputValue()) === "cara@example.test")
  pass(
    `${view}: it is not listed`,
    (await list.getByRole("button", { name: "Remove cara@example.test" }).count()) === 0,
  )
  await shot(page, `people-refused-${view}`)
  await context.unroute(/\/browser-access\/policies\//, no)
  await field.fill("")

  // A failure toast: ending the list is refused.
  const closed = (route) =>
    route.request().method() === "PATCH"
      ? refuse(route, 500, { code: "internal_error", message: "The server could not do this." })
      : route.fallback()
  await context.route(/\/api\/v1\/tunnels\/tunnel_p1$/, closed)
  await access.click()
  await page.getByRole("menuitemradio", { name: /^Only me/ }).click()
  await page.getByRole("alertdialog").getByRole("button", { name: "Only me" }).click()
  const toast = page.locator("[data-sonner-toast]").filter({ hasText: "Couldn’t change who can open it" })
  await toast.locator("[data-error-reference]").waitFor()
  pass(`${view}: “Reference:” is on one line`, await oneLine(toast.getByText("Reference:", { exact: true })))
  pass(`${view}: the reference is on one line`, await oneLine(toast.locator("[data-error-reference]")))
  await shot(page, `error-toast-${view}`)
  await context.unroute(/\/api\/v1\/tunnels\/tunnel_p1$/, closed)

  for (const name of ["ben@example.test", "ana@example.test"]) {
    const [request] = await Promise.all([
      posted(page, "PUT", /\/browser-access\//),
      list.getByRole("button", { name: `Remove ${name}` }).click(),
    ])
    pass(`${view}: the X saves at once`, !(request.postDataJSON().allowed_emails ?? []).includes(name))
    await list.getByRole("button", { name: `Remove ${name}` }).waitFor({ state: "detached" })
  }
}

async function network(context, page, view) {
  const service = {
    id: "svc_office",
    name: "office",
    kind: "subnet",
    scope: "machine",
    machine_id: "m1",
    machine_alias: "homelab",
    fqdn: "office.homelab.boats.example.test",
    target: "192.168.31.0/24",
    ports: [],
    host_count: 1,
    can_manage: true,
    can_maintain: true,
    reachable_by_you: true,
    created_by: { id: "acc_0", display_name: "Ana Kovač", email: "ana@example.test" },
    created_at: "2026-01-01T00:00:00Z",
  }
  const device = {
    ip: "192.168.31.30",
    name: "nas",
    address: "127.100.128.7",
    ports: [22, 5068, "53/udp"],
    ports_checking: false,
  }
  const apple = { ...device, ip: "192.168.31.40", name: "apple", address: "127.100.128.8", service_id: "svc_apple" }
  const missed = {
    ...device,
    ip: "192.168.31.50",
    name: "printer",
    address: "127.100.128.9",
    last_seen: service.created_at,
  }
  const published = { ...service, id: "svc_apple", name: "apple", kind: "host", target: apple.ip, ports: [22] }
  await context.route(/\/api\/v1\/services\?/, (route) =>
    json(route, "services", "get", {
      items: [service, published],
      total: 2,
      pagination: { limit: 50, offset: 0, total: 2, next_offset: null },
    }),
  )
  await context.route(/\/api\/v1\/services\/svc_office\/hosts/, (route) =>
    json(route, "services/svc_office/hosts", "get", {
      items: [device, apple, missed],
      total: 3,
      pagination: { limit: 50, offset: 0, total: 3, next_offset: null },
    }),
  )
  await visit(page, "/?tab=services")
  await page.getByText("office", { exact: true }).filter({ visible: true }).first().click()
  const panel = page.getByRole("dialog")
  await panel.getByText("SSH by a device’s own IP").waitFor()
  const said = await panel.innerText()
  pass(`${view}: the network's example is its first device's own IP`, /ssh user@192\.168\.31\.30\./.test(said), said)
  await shot(page, `network-panel-${view}`)
  pass(
    `${view}: a device a scan missed says when it was last seen, on one line`,
    await oneLine(panel.getByText("Last seen")),
  )
  await panel.getByRole("button", { name: /192\.168\.31\.40/ }).click()
  await panel.getByRole("heading", { name: "apple", exact: true }).waitFor()
  pass(`${view}: a published device opens as its own service`, true)
  await panel.getByRole("button", { name: "office", exact: true }).click()
  await panel.getByRole("button", { name: /192\.168\.31\.30/ }).click()
  await panel.getByRole("heading", { name: "SSH", exact: true }).waitFor()
  const commands = (await panel.locator("code").allInnerTexts()).filter((text) => text.startsWith("ssh "))
  pass(
    `${view}: a device has ssh by name and by its computer IP, once each`,
    commands.length === 2 && commands[1] === "ssh user@127.100.128.7" && /192\.168\.31\.30\./.test(commands[0]),
    commands.join(" | "),
  )
  // Ports without a ready command are named too.
  await panel.getByRole("heading", { name: "Ports", exact: true }).waitFor()
  const all = await panel.innerText()
  pass(`${view}: a device names every port it has`, all.includes("5068") && all.includes("53/udp"), all)
  await shot(page, `network-device-${view}`)
}

/** The services table at the widths people use: the machine is in the line under the name, and no port is cut. */
async function table(context, page, view) {
  const base = {
    scope: "machine",
    machine_id: "m1",
    machine_alias: "victus-win",
    can_manage: true,
    can_maintain: true,
    reachable_by_you: true,
    created_by: { id: "acc_0", display_name: "Ana Kovač", email: "ana@example.test" },
    created_at: "2026-01-01T00:00:00Z",
  }
  const named = (name) => ({ name, id: `svc_${name}`, fqdn: `${name}.victus-win.boats.example.test` })
  const items = [
    { ...base, ...named("cameras"), kind: "host", target: "192.168.31.133", ports: [22, 5000, 5001, 8080] },
    { ...base, ...named("office"), kind: "subnet", target: "192.168.31.0/24", ports: [], host_count: 3 },
  ]
  await context.route(/\/api\/v1\/services\?/, (route) =>
    json(route, "services", "get", {
      items,
      total: 2,
      pagination: { limit: 50, offset: 0, total: 2, next_offset: null },
    }),
  )
  const whole = (locator) =>
    locator.evaluate((element) => {
      for (let at = element; at && at.tagName !== "TR"; at = at.parentElement)
        if (at.scrollWidth > at.clientWidth + 1 && getComputedStyle(at).display !== "inline") return false
      return true
    })
  await visit(page, "/?tab=services")
  for (const width of view === "1440" ? [1440, 1280, 1024] : [390]) {
    await page.setViewportSize({ width, height: 900 })
    const row = page.getByRole("row").filter({ hasText: "cameras" })
    await row.getByText("via victus-win").waitFor()
    if (width >= 1024) pass(`${width}: every port is shown`, await whole(row.getByText("22, 5000, 5001, 8080")))
    pass(`${width}: the machine under the name is whole`, await whole(row.getByText("via victus-win")))
    await shot(page, `services-table-${width}`)
  }
  if (view !== "1440") return
  await page.setViewportSize({ width: 1440, height: 900 })
  // On Pro, where a public tunnel is anyone's.
  await context.addCookies([{ name: "pb-dev-session", value: "pro", url: origin }])
  await visit(page, "/tunnels")
  for (const text of ["Anyone with the link", "Anyone with the address", "eu.tunnel.example.test:25565", "TCP + UDP"])
    pass(
      `the tunnels table shows all of “${text}”`,
      await whole(page.getByRole("row").getByText(text, { exact: true }).filter({ visible: true }).first()),
    )
  await shot(page, "tunnels-table-1440")
}

/** Deleted recordings are listed only when the filter asks, also when the workspace has no other. */
async function deleted(context, page, view) {
  const listed = () =>
    page.locator("[data-recording-id]").evaluateAll((rows) => rows.map((row) => row.dataset.recordingId))
  const gone = (ids) => ids.map((id) => id.startsWith("rec_5"))
  const choose = async () => {
    await page.getByRole("button", { name: "Filter", exact: true }).click()
    await page.getByRole("menuitemradio", { name: "Deleted" }).click()
    await page.locator('[data-recording-id^="rec_5"]').first().waitFor()
  }
  await visit(page, "/terminals?view=recordings")
  await page.locator("[data-recording-id]").first().waitFor()
  pass(`${view}: no deleted recording is listed`, !gone(await listed()).includes(true))
  await choose()
  pass(`${view}: Deleted lists only those`, !gone(await listed()).includes(false))
  await shot(page, `recordings-deleted-${view}`)

  // Nothing but deleted ones: the list and its filter stay, so that they can be chosen.
  await context.route(/\/api\/v1\/teams\/personal\/recordings\?/, (route) =>
    route.request().url().includes("deleted=true")
      ? route.fallback()
      : json(route, "teams/personal/recordings", "get", {
          items: [],
          total: 0,
          pagination: { limit: 50, offset: 0, total: 0, next_offset: null },
          team_id: "personal",
          chain: [],
        }),
  )
  await visit(page, "/terminals?view=recordings")
  await page.getByText("No recordings here.").waitFor()
  await choose()
  pass(`${view}: with only deleted ones, they can still be chosen`, true)
}

/** The Activity page with sentences the server writes; its pictures are for looking at. */
async function logs(context, page, view) {
  const ana = { kind: "user", id: "acc_ana", display_name: "Ana Kovač" }
  const pb = { kind: "system", id: "system" }
  const homelab = { id: "m1", name: "homelab" }
  const machine = { kind: "machine", ...homelab }
  const named = (kind, name) => ({ kind, id: name, name })
  const events = [
    [
      ana,
      "policy.updated",
      "team",
      "changed the access policy of",
      named("team", "Platform"),
      {
        changes: [
          {
            field: "rule",
            before: "allow group:dev on tag:ci: terminal",
            after: "allow group:dev on tag:ci: terminal, exec",
          },
          {
            field: "rule",
            before: "",
            after: "allow role:member on machine:homelab: files",
          },
        ],
      },
    ],
    [pb, "service.followed", "network", "followed", named("machine_service", "nas from 10.0.0.5 to 10.0.0.51")],
    [
      ana,
      "service.address_changed",
      "network",
      "changed the address of",
      named("machine_service", "printer from 10.0.0.7 to 10.0.0.9"),
    ],
    [
      ana,
      "machine.renamed",
      "machines",
      "renamed the machine",
      machine,
      { changes: [{ field: "name", before: "lab", after: "homelab" }] },
    ],
    [
      ana,
      "api_token.refused",
      "account",
      "was refused with the API token",
      named("api_token", "deploy"),
      {
        result: "denied",
        reason: "outside_token_scope",
      },
    ],
    [ana, "user.sign_in_failed", "account", "failed to sign in", { ...ana, kind: "user" }, { result: "denied" }],
    [ana, "user.signed_out_elsewhere", "account", "signed out everywhere else", { ...ana, kind: "user" }],
    [ana, "inspector.opened", "network", "opened the inspector of", named("tunnel", "shop")],
    [ana, "server.pool_changed", "network", "changed which servers are used by", named("team", "Platform")],
    [pb, "agent.token_reused", "agents", "an AI agent was signed out because a used token came back", { ...ana }],
  ]
  const items = events.map(([actor, action, area, phrase, target, more], i) => ({
    id: `evt_${i}`,
    occurred_at: new Date(Date.now() - (i + 1) * 420_000).toISOString(),
    workspace: "personal",
    action,
    area,
    phrase,
    actor,
    target,
    result: "success",
    ...(target.kind === "machine" ? { machine: homelab } : {}),
    ...more,
  }))
  await context.route(/\/api\/v1\/activity(\?|$)/, (route) =>
    json(route, "activity", "get", { items, retention_days: 30 }),
  )
  // /logs hydrates the default query on the server from pages-stub.mjs, so pick a range so the browser fetches the stubbed items.
  await visit(page, "/logs?range=month")
  for (const item of items) {
    // mcpPhrase overrides agent.* phrases in the console (console/lib/mcp-agents.ts).
    const sentence =
      item.action === "agent.token_reused"
        ? "An AI agent was signed out: a used token came back"
        : item.phrase.charAt(0).toUpperCase() + item.phrase.slice(1)
    await page.locator("[data-log-row]").getByText(sentence, { exact: true }).waitFor()
  }
  await shot(page, `logs-${view}`)
  await page.locator("[data-log-row]").filter({ hasText: "Changed the access policy of" }).locator("button").click()
  const dialog = page.getByRole("dialog")
  await dialog.waitFor()
  for (const label of ["Rule 1", "Rule 2"]) {
    const row = dialog.locator("dl > div").filter({ has: page.locator("dt", { hasText: new RegExp(`^${label}$`) }) })
    await row.locator("dt").waitFor()
    const uncut = await row.locator("dd").evaluate((element) => element.scrollWidth <= element.clientWidth)
    pass(`${view}: ${label} is not cut`, uncut)
  }
  await shot(page, `logs-details-${view}`)
  pass(`${view}: Activity lists the new sentences and opens one`, true)
}

/** Who has access to a machine: what the policy gives is ticked and fixed, a search finds people, several are changed at once. */
async function accessDialog(context, page, view) {
  await context.addCookies([{ name: "pb-workspace", value: "acme", url: origin }])
  await visit(page, "/team#machine-access")
  const table = page.locator("[data-machine-access]")
  await table.getByText("Team, 1 person", { exact: true }).waitFor()
  pass(`${view}: a machine the policy opens to people says so`, await table.getByText("3 people").isVisible())
  await table.scrollIntoViewIfNeeded()
  await shot(page, `access-list-${view}`)
  await table
    .getByRole("button", { name: /^Manage access to/ })
    .first()
    .click()
  const dialog = page.getByRole("dialog").filter({ hasText: "Access to" })
  const box = (name) => dialog.getByRole("checkbox", { name: new RegExp(`^${name}`) })
  await box("Run commands").waitFor()
  pass(
    `${view}: until the team allows private access, the dialog says only that about it`,
    (await dialog.getByText("The team has not allowed private access yet.").isVisible()) &&
      (await dialog.getByText("Reach its services").count()) === 0,
  )
  await shot(page, `access-private-off-${view}`)
  await context.addCookies([{ name: "pb-stub", value: "teamprivate", url: origin }])
  await page.reload() // the address is the same, so visiting it again loads nothing
  await visit(page, "/team#machine-access")
  await table
    .getByRole("button", { name: /^Manage access to/ })
    .first()
    .click()
  await box("Run commands").waitFor()
  pass(
    `${view}: what the policy gives is ticked, fixed and links to the policy`,
    (await box("Run commands").getAttribute("aria-checked")) === "true" &&
      (await box("Run commands").getAttribute("aria-disabled")) === "true" &&
      (await dialog.getByRole("link", { name: "access policy" }).getAttribute("href")) === "/access",
  )
  await shot(page, `access-dialog-${view}`)
  await dialog.getByRole("button", { name: "Everyone in the team" }).click()
  const search = page.getByPlaceholder("Search members")
  await page.getByRole("option", { name: "Ana Kovač" }).click()
  await search.press("Escape")
  await dialog.getByText("Always allowed: owns this machine", { exact: true }).waitFor()
  pass(
    `${view}: the owner of the machine always has its tunnels`,
    (await box("Tunnels").getAttribute("aria-checked")) === "true" &&
      (await box("Tunnels").getAttribute("aria-disabled")) === "true" &&
      (await box("SSH").getAttribute("aria-disabled")) !== "true",
  )
  await shot(page, `access-owner-${view}`)
  await dialog.getByRole("button", { name: "Ana Kovač" }).click()
  await page.getByRole("option", { name: "Ana Kovač" }).click()
  await search.fill("ben")
  await page.getByRole("option", { name: "Chloe Martin" }).waitFor({ state: "detached" })
  await shot(page, `access-people-search-${view}`)
  await page.getByRole("option", { name: "Ben Osei" }).click()
  await search.fill("")
  await page.getByRole("option", { name: "Chloe Martin" }).click()
  await shot(page, `access-picker-${view}`)
  await search.press("Escape")
  await dialog.getByRole("button", { name: "Ben Osei, Chloe Martin" }).waitFor()
  await dialog.locator('[role=checkbox][aria-checked="mixed"]').first().waitFor()
  pass(
    `${view}: what only some of them have is mixed`,
    (await box("SSH").getAttribute("aria-checked")) === "mixed" &&
      (await box("Tunnels").getAttribute("aria-checked")) === "mixed" &&
      (await box("Files").getAttribute("aria-checked")) === "false",
  )
  pass(
    `${view}: a line about one of the chosen people names them`,
    (await dialog.getByText("Given to Chloe Martin by the access policy").isVisible()) &&
      (await dialog.getByText("Blocked for Chloe Martin by the access policy").isVisible()),
  )
  await box("Files").click()
  await shot(page, `access-mixed-${view}`)
  const sent = page.waitForRequest((r) => r.method() === "POST" && r.url().endsWith("/teams/acme/machine-access"))
  await dialog.getByRole("button", { name: "Save access" }).click()
  const { account_ids, add, remove, everyone } = (await sent).postDataJSON()
  pass(
    `${view}: saving sends the chosen people and only what was touched, once`,
    JSON.stringify([account_ids, add, remove, everyone]) ===
      JSON.stringify([["acc_1", "acc_2"], ["files"], [], undefined]),
    JSON.stringify({ account_ids, add, remove, everyone }),
  )
  await dialog.waitFor({ state: "detached" })
  await context.addCookies([{ name: "pb-stub", value: "none", url: origin }])
}

/** The team's Machine access: an owner or admin has the section even with no machine, and the add-machine line links to it; a member has neither. */
async function machineAccess(context, page, view) {
  // The team page's reads arrive from the server (WithSession), so the empty machine list is the stub's to serve (pb-stub=teamnomachines), not a browser route's.
  await context.addCookies([
    { name: "pb-workspace", value: "acme", url: origin },
    { name: "pb-stub", value: "teamnomachines", url: origin },
  ])
  const heading = page.getByRole("heading", { name: "Machine access" })
  await visit(page, "/team#machine-access")
  await heading.waitFor()
  await page.waitForTimeout(800)
  const box = await heading.boundingBox()
  pass(
    `${view}: /team#machine-access scrolls the section into view`,
    box !== null && box.y >= 0 && box.y < Number(view),
    JSON.stringify(box),
  )
  pass(
    `${view}: with no machine, its table says No machines yet`,
    (await page.getByText("No machines yet", { exact: true }).filter({ visible: true }).count()) === 1,
    `rows=${JSON.stringify(
      await page
        .locator("[data-machine-access]")
        .allInnerTexts()
        .catch(() => [])
        .then((texts) => texts.map((text) => text.replace(/\s+/g, " ").slice(0, 120))),
    )}`,
  )
  await shot(page, `machine-access-${view}`)

  const noteHref = async () => {
    await visit(page, "/")
    await page.getByRole("button", { name: /^Add machine/ }).click()
    const note = page.locator('[data-new-machine-access=""]')
    await note.waitFor()
    const href = (await note.locator("a").count()) ? await note.locator("a").first().getAttribute("href") : null
    await page.keyboard.press("Escape")
    await note.waitFor({ state: "detached" }).catch(() => {})
    return href
  }
  pass(`${view}: the add-machine line links to the section for an owner`, (await noteHref()) === "/team#machine-access")

  await context.addCookies([{ name: "pb-dev-session", value: "member", url: origin }])
  await visit(page, "/team")
  await page.getByRole("tab", { name: /^Members/ }).waitFor()
  pass(
    `${view}: a member has no Machine access section`,
    (await heading.count()) === 0,
    `headings=${await heading.count()}`,
  )
  pass(`${view}: the add-machine line has no link for a member`, (await noteHref()) === null)
}

/** Search rows for machines and services: the address, the computer IP and the app IP on one line, the later ones giving way on a phone. */
async function search(context, page, view) {
  const base = {
    scope: "machine",
    machine_id: "m1",
    machine_alias: "homelab",
    can_manage: true,
    can_maintain: true,
    reachable_by_you: true,
    created_by: { id: "acc_0", display_name: "Ana Kovač", email: "ana@example.test" },
    created_at: "2026-01-01T00:00:00Z",
  }
  const published = [
    {
      ...base,
      name: "nas",
      id: "svc_nas",
      fqdn: "nas.homelab.boats.test",
      kind: "host",
      target: "192.168.31.133",
      ports: [22],
      address: "127.100.128.7",
    },
    { ...base, name: "jellyfin", id: "svc_jelly", fqdn: "jellyfin.homelab.boats.test", kind: "port", port: 8096 },
  ]
  await context.route(/\/api\/v1\/services\?/, (route) =>
    json(route, "services", "get", {
      items: published,
      total: published.length,
      pagination: { limit: 50, offset: 0, total: published.length, next_offset: null },
    }),
  )
  await context.route(/\/api\/v1\/search\?/, (route) =>
    route.fulfill({
      json: {
        data: {
          groups: [
            {
              type: "machine",
              more: false,
              items: [{ id: "m1", name: "homelab", address: "127.100.1.7", online: true }],
            },
            {
              type: "port_name",
              more: false,
              items: [
                {
                  id: "svc_nas",
                  name: "nas",
                  detail: "192.168.31.133 on homelab",
                  address: "127.100.128.7",
                  machine_id: "m1",
                },
                {
                  id: "svc_jelly",
                  name: "jellyfin",
                  detail: "Port 8096 on homelab",
                  address: "jellyfin.homelab.boats.test",
                  machine_id: "m1",
                },
              ],
            },
          ],
          failed: [],
        },
      },
    }),
  )
  await context.route(/\/api\/v1\/machines\/m1(\?|$)/, async (route) => {
    if (route.request().method() !== "GET") return route.fallback()
    const response = await route.fetch()
    const body = await response.json()
    body.data.assigned_ip = "127.100.1.7"
    return route.fulfill({ json: body })
  })
  await visit(page, "/")
  await page.waitForFunction(
    () =>
      /Mac|iPhone|iPad/.test(navigator.platform) ||
      [...document.querySelectorAll('button[aria-label="Search"] kbd')].some((key) => key.textContent === "Ctrl K"),
  )
  await page.keyboard.press("Control+k")
  await page.locator("[data-slot=command-input]").waitFor()
  await page.keyboard.type("nas", { delay: 50 })
  const visible = async (text) => (await page.getByText(text, { exact: true }).filter({ visible: true }).count()) > 0
  const wide = view === "1440"
  if (wide) await page.getByText("127.100.1.7:8096", { exact: true }).waitFor()
  else await page.getByText("jellyfin.homelab.boats.test", { exact: true }).waitFor()
  pass(
    `${view}: a service row shows its address on one line`,
    (await visible("nas.homelab.boats.test")) &&
      (await oneLine(page.getByText("nas.homelab.boats.test", { exact: true }).first())),
  )
  pass(
    `${view}: a service row shows the computer IP ${wide ? "" : "not "}on this screen`,
    (await visible("127.100.128.7")) === wide,
  )
  pass(
    `${view}: a service row shows the app IP ${wide ? "" : "not "}on this screen`,
    (await visible("100.127.128.7")) === wide,
  )
  pass(
    `${view}: a port row shows its machine's IP with the port ${wide ? "" : "not "}on this screen`,
    (await visible("127.100.1.7:8096")) === wide,
  )
  pass(
    `${view}: a machine row shows its address, not only its IP`,
    (await visible("homelab.boats.test")) && (await visible("127.100.1.7")) === wide,
  )
  await shot(page, `search-${view}`)
}

/** The account menu's theme: System, Light and Dark side by side on one line of 32px, reached by arrow keys, picked without the menu closing. */
async function accountMenu(context, page, view) {
  await visit(page, "/")
  if (view === "390")
    await page
      .getByRole("button", { name: /sidebar/i })
      .first()
      .click()
  const group = page.locator('[data-slot="dropdown-menu-radio-group"]')
  const choice = (label) => group.locator('[data-slot="dropdown-menu-radio-item"]', { hasText: label })
  const checked = (label) =>
    choice(label).evaluate(
      (element) => element.getAttribute("aria-checked") === "true" || element.hasAttribute("data-checked"),
    )
  const open = async () => {
    await page.locator('[data-slot="sidebar-footer"] button').filter({ visible: true }).click()
    await group.waitFor()
  }
  const whole = (label) =>
    choice(label).evaluate(
      (element) => element.scrollWidth <= element.clientWidth + 1 && element.scrollHeight <= element.clientHeight + 1,
    )
  await open()
  const boxes = {}
  for (const label of ["System", "Light", "Dark"]) boxes[label] = await choice(label).boundingBox()
  pass(
    `${view}: the three theme choices stand on one line`,
    Boolean(boxes.System && boxes.Light && boxes.Dark) &&
      Math.abs(boxes.System.y - boxes.Light.y) <= 2 &&
      Math.abs(boxes.Light.y - boxes.Dark.y) <= 2 &&
      boxes.System.x < boxes.Light.x &&
      boxes.Light.x < boxes.Dark.x,
    JSON.stringify(boxes),
  )
  const groupBox = await group.boundingBox()
  pass(`${view}: the theme choices are 32px high`, groupBox?.height === 32, JSON.stringify(groupBox))
  pass(
    `${view}: no theme choice's text is cut or wrapped`,
    (await whole("System")) && (await whole("Light")) && (await whole("Dark")),
  )

  const reached = new Set()
  const seen = async () => {
    const text = await page.evaluate(() => {
      const marked = document.querySelector('[data-slot="dropdown-menu-content"] [data-highlighted]')
      return ((marked ?? document.activeElement)?.textContent ?? "").trim()
    })
    for (const label of ["System", "Light", "Dark"]) if (text.includes(label)) reached.add(label)
  }
  await seen()
  for (let at = 0; at < 6; at++) {
    await page.keyboard.press("ArrowDown")
    await seen()
  }
  for (let at = 0; at < 6; at++) {
    await page.keyboard.press("ArrowUp")
    await seen()
  }
  pass(`${view}: the arrow keys reach every theme choice`, reached.size === 3, [...reached].join(", "))

  await choice("Light").click()
  await page.waitForFunction(() => document.documentElement.classList.contains("light"))
  pass(
    `${view}: picking Light themes the page and keeps the menu open`,
    (await checked("Light")) && (await group.isVisible()),
  )
  await shot(page, `account-theme-light-${view}`)
  await choice("Dark").click()
  await page.waitForFunction(() => document.documentElement.classList.contains("dark"))
  pass(
    `${view}: picking Dark themes the page and keeps the menu open`,
    (await checked("Dark")) && (await group.isVisible()),
  )
  await shot(page, `account-theme-dark-${view}`)
}

const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
const views = {
  1440: { viewport: { width: 1440, height: 900 } },
  390: { viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true },
}
for (const [view, device] of Object.entries(views)) {
  const probe = await browser.newContext()
  await probe.addCookies([{ name: "pb-dev-session", value: "rows", url: origin }])
  const me = (await (await probe.request.get(`${origin}/api/v1/me`, { timeout: 90_000 })).json()).data
  await probe.close()
  for (const run of [
    tokens,
    recipes,
    vaultPicker,
    network,
    table,
    deleted,
    people,
    logs,
    machineAccess,
    accessDialog,
    search,
    accountMenu,
  ]) {
    const { context, page } = await open(browser, device, me)
    try {
      await ([people, network, table, deleted, logs, machineAccess, accessDialog, search, accountMenu].includes(run)
        ? run(context, page, view)
        : run(page, view))
    } catch (error) {
      pass(`${view}: ${run.name} finished`, false, String(error.message).split("\n").slice(0, 3).join(" | "))
      await shot(page, `failed-${run.name}-${view}`)
    }
    await context.close()
  }
}
await browser.close()
process.exit(failed ? 1 : 0)
