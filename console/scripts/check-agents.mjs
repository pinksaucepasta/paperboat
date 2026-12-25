// Browser check of Settings > AI agents: the empty page with its connect tiles, the setup dialogs, a list of agents, the Permissions
// dialog (grant with confirmation, take back without), Disconnect, the approval page in every state, and the AI agents activity.
// It runs the console from this checkout against a small stub control plane (no real server, nothing is sent or changed).
// usage: node scripts/check-agents.mjs     PW_MODULE=<playwright-core index.js> PW_CHROMIUM=<chrome path> when not installed
//        SHOTS=<dir> also saves a desktop (1280) and phone (390) screenshot of every screen
// It starts `next dev` on a free port with PAPERBOAT_SERVER_URL pointing at the stub. Exits 1 when a step fails.
import { createServer } from "node:http"
import { spawn } from "node:child_process"
import { mkdirSync } from "node:fs"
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
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })

const minutes = (n) => new Date(Date.now() + n * 60_000).toISOString()
const issuer = "https://api.example.test"
const claudeCode = {
  id: "c1",
  client_id: "https://claude.ai/oauth/claude-code.json",
  client_name: "Claude Code",
  connected_at: minutes(-60 * 24 * 9),
  last_used_at: minutes(-35),
  write_toolsets: [],
  write_updated_at: null,
}
const cursor = {
  id: "c2",
  client_id: "https://cursor.com/oauth/client.json",
  client_name: "Cursor",
  connected_at: minutes(-60 * 24 * 3),
  last_used_at: minutes(-60 * 5),
  write_toolsets: ["machines", "tunnels"],
  write_updated_at: minutes(-60 * 24),
}
const chatgpt = {
  id: "c3",
  client_id: "https://chatgpt.com/mcp/client-metadata.json",
  client_name: null,
  connected_at: minutes(-60),
  last_used_at: null,
  write_toolsets: [],
  write_updated_at: null,
}
const longValue = "tunnel-with-a-long-name-" + "0123456789abcdef".repeat(12)
const approval = (id, state, over = {}) => ({
  id,
  mcp_client_id: "c2",
  client_id: cursor.client_id,
  tool: "tunnel_delete",
  arguments: { workspace: "personal", tunnel: longValue, note: "line one\nline two", options: { keep_dns: true } },
  question: `Delete the tunnel "blog" (tunnel_7). Its address stops working for good.`,
  created_at: minutes(-2),
  expires_at: minutes(8),
  decided_at: state === "pending" ? null : minutes(-1),
  state,
  ...over,
})
const state = {
  clients: [],
  approvals: {},
  calls: { patch: [], delete: [], approve: [], deny: [] },
  unstubbed: new Set(),
}
const event = (id, action, details, minutesAgo, phrase) => ({
  id,
  occurred_at: minutes(-minutesAgo),
  workspace: "personal",
  action,
  area: "agents",
  phrase,
  actor: { kind: "user", id: "usr_1", email: "ana@example.test" },
  target: { kind: "user", id: "usr_1" },
  result: "success",
  details,
})
const activity = [
  event(
    "e1",
    "agent.tool_called",
    {
      tool: "tunnel_delete",
      client_name: "Cursor",
      outcome: "ok",
      duration_ms: 412,
      source: "hosted",
      authorization_id: "c2",
    },
    3,
    "an AI agent called a tool",
  ),
  event(
    "e2",
    "agent_approval.used",
    { approval_id: "ap1", tool: "tunnel_delete", authorization_id: "c2" },
    3,
    "an AI agent ran an approved call",
  ),
  event(
    "e3",
    "agent_approval.approved",
    { approval_id: "ap1", tool: "tunnel_delete", authorization_id: "c2" },
    4,
    "approved an AI agent's call",
  ),
  event(
    "e4",
    "agent_approval.requested",
    { approval_id: "ap1", tool: "tunnel_delete", authorization_id: "c2" },
    5,
    "an AI agent asked for approval of a call",
  ),
  event(
    "e5",
    "agent.tool_called",
    {
      tool: "machine_update",
      client_name: "Claude Code",
      outcome: "ok",
      duration_ms: 90,
      source: "local",
      authorization_id: "c1",
    },
    30,
    "an AI agent called a tool",
  ),
  event(
    "e6",
    "agent.tool_called",
    {
      tool: "tunnel_delete",
      client_name: "Claude Code",
      outcome: "denied",
      duration_ms: 12,
      source: "hosted",
      authorization_id: "c1",
    },
    40,
    "an AI agent called a tool",
  ),
  event(
    "e7",
    "agent.permissions_changed",
    {
      client_name: "Cursor",
      client_id: cursor.client_id,
      gained: ["machines", "tunnels"],
      lost: [],
      toolsets: ["machines", "tunnels"],
    },
    60 * 24,
    "changed what an AI agent may change",
  ),
  event(
    "e8",
    "agent.connected",
    { client_name: "Claude Code", client_id: claudeCode.client_id, authorization_id: "c1" },
    60 * 24 * 9,
    "connected an AI agent",
  ),
]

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
    return ok(response, { items: [{ id: "personal", name: "Personal", kind: "personal", role: "owner" }] })
  if (get && path === "announcements") return ok(response, { banner: null, notices: [], unread: 0 })
  if (get && path === "client-configuration")
    return ok(response, { installer_base_url: "https://get.example.test", issuer })
  if (get && path === "mcp-clients") return ok(response, { clients: state.clients })
  const client = path.match(/^mcp-clients\/([^/]+)$/)
  if (client) {
    const found = state.clients.find((item) => item.id === decodeURIComponent(client[1]))
    if (!found) return fail(response, 404, "not_found", "Not found.")
    if (method === "PATCH") {
      const body = await read(request)
      state.calls.patch.push({ id: found.id, ...body })
      found.write_toolsets = body.write_toolsets
      return ok(response, { client: found })
    }
    if (method === "DELETE") {
      state.calls.delete.push(found.id)
      state.clients = state.clients.filter((item) => item !== found)
      return ok(response, { client: found })
    }
  }
  const one = path.match(/^mcp-approvals\/([^/]+)(?:\/(approve|deny))?$/)
  if (one) {
    const found = state.approvals[decodeURIComponent(one[1])]
    if (!found) return fail(response, 404, "not_found", "Not found.")
    if (get && !one[2]) return ok(response, { approval: found })
    if (method === "POST" && one[2]) {
      state.calls[one[2]].push(found.id)
      found.state = one[2] === "approve" ? "approved" : "denied"
      found.decided_at = new Date().toISOString()
      return ok(response, { approval: found })
    }
  }
  if (get && path === "activity") return ok(response, { items: activity, retention_days: 30 })
  if (get) {
    state.unstubbed.add(path)
    return ok(response, { items: [], total: 0 })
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
  const context = await browser.newContext({ viewport: { width: 1280, height: 900 } })
  await context.addCookies([{ name: "pb-dev-session", value: "stub", url: origin }])
  await context.grantPermissions(["clipboard-read", "clipboard-write"], { origin }).catch(() => {})
  page = await context.newPage()
  if (process.env.DEBUG)
    page.on("console", (message) => console.log(`[browser ${message.type()}]`, message.text().slice(0, 300)))
  const slow = { timeout: 60_000 }
  const overflow = () =>
    page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
  // The screen as it is now at desktop and at phone width: a screenshot of each, and no sideways scroll on the phone.
  const both = async (name, fullPage = true) => {
    for (const [label, width, height] of [
      ["1280", 1280, 900],
      ["390", 390, 844],
    ]) {
      await page.setViewportSize({ width, height })
      await page.waitForTimeout(250)
      if (shots) await page.screenshot({ path: `${shots}/${name}-${label}.png`, fullPage })
      if (width === 390)
        check(`${name}: phone (390 px) has no horizontal scroll`, (await overflow()) <= 0, `${await overflow()}px`)
    }
    await page.setViewportSize({ width: 1280, height: 900 })
  }

  // 1. No agents: the empty page shows the connect tiles inline.
  await page.goto(`${origin}/settings/agents`, { timeout: 120_000 })
  await page.getByText("No agents connected").waitFor(slow)
  const tiles = page.locator("[data-connect]")
  check("empty: one tile per client (29)", (await tiles.count()) === 29, String(await tiles.count()))
  check(
    "empty: no list and no Connect button in the heading",
    (await page.getByRole("button", { name: "Connect an agent" }).count()) === 0,
  )
  check(
    "sidebar: AI agents follows Access",
    /Access\s+AI agents/.test(await text(page.locator("[data-sidebar='content'], nav").first())),
  )
  await both("agents-empty")

  // 2. A tile opens its steps with the address from the server's own configuration.
  await tiles.filter({ hasText: "Claude Code" }).click()
  let dialog = page.getByRole("dialog")
  await dialog.getByRole("heading", { name: "Connect Claude Code" }).waitFor(slow)
  check("claude code: one step", (await dialog.locator("ol > li").count()) === 1)
  check(
    "claude code: the add command carries the server's address",
    (await text(dialog)).includes(`claude mcp add --transport http paperboat ${issuer}/v1/mcp`),
  )
  check("claude code: the local install is offered", (await text(dialog)).includes("pb mcp install claude-code"))
  await both("connect-claude-code", false)
  await page.keyboard.press("Escape")
  await dialog.waitFor({ state: "detached" })
  check(
    "closing the dialog returns focus to the tile",
    await page.evaluate(() => document.activeElement?.getAttribute("data-connect") === "claude-code"),
  )
  await page.locator("[data-connect=cursor]").click()
  dialog = page.getByRole("dialog")
  await dialog.getByRole("heading", { name: "Connect Grok Build", exact: true }).waitFor(slow)
  check("cursor: mcp.json carries the address", (await text(dialog)).includes(`"url": "${issuer}/v1/mcp"`))
  check(
    "cursor: links to its docs",
    (await dialog.getByRole("link", { name: "Docs" }).getAttribute("href")) ===
      "https://docs.grok.com/build/agents-window/mcp",
  )
  await both("connect-cursor", false)
  await dialog.getByRole("button", { name: "All agents" }).click()
  await dialog.getByText("Another agent").click()
  check(
    "another agent: the API token gets only what is needed",
    (await text(dialog)).includes("only what the agent needs"),
  )
  await both("setup-another-agent", false)
  await dialog.getByRole("button", { name: "All agents" }).click()
  check("the dialog's back button returns to the client list", (await dialog.locator("[data-connect]").count()) === 29)
  await page.keyboard.press("Escape")

  // 3. Three agents.
  state.clients = [{ ...claudeCode }, { ...cursor }, { ...chatgpt }]
  await page.goto(`${origin}/settings/agents`, { timeout: 120_000 })
  // The static shell and the streamed page can both be in the DOM for a moment; wait until exactly the three rows are.
  await page.waitForFunction(() => document.querySelectorAll("[data-agent]").length === 3, null, slow)
  const row = (id) => page.locator(`[data-agent="${id}"]`)
  check(
    "list: three rows, no tiles",
    (await page.locator("[data-agent]").count()) === 3 && (await page.locator("[data-connect]").count()) === 0,
  )
  check(
    "list: read only agent",
    (await text(row("c1"))).includes("Claude Code (claude.ai)") && (await text(row("c1"))).includes("Read only"),
  )
  check("list: agent with toolsets", (await text(row("c2"))).includes("Read, and: Machines, Tunnels"))
  check(
    "list: unnamed agent is called by its client's host, never used",
    (await text(row("c3"))).includes("chatgpt.com") && (await text(row("c3"))).includes("never used"),
  )
  check(
    "list: full client id on hover",
    (await row("c1").locator("[title]").first().getAttribute("title")) === claudeCode.client_id,
  )
  check(
    "list: Connect an agent is in the heading",
    (await page.getByRole("button", { name: "Connect an agent" }).count()) === 1,
  )
  await both("agents-three")
  await page.getByRole("button", { name: "Connect an agent" }).click()
  await both("connect-tiles", false)
  check(
    "Connect an agent opens the client tiles",
    (await page.getByRole("dialog").locator("[data-connect]").count()) === 29,
  )
  await page.keyboard.press("Escape")
  await page.getByRole("dialog").waitFor({ state: "detached" })

  // 4. Permissions: nothing ticked for a read only agent; granting asks to confirm, taking back doesn't.
  const permissions = page.getByRole("button", { name: "Permissions of Claude Code" })
  await permissions.click()
  dialog = page.getByRole("dialog")
  await dialog.getByRole("heading", { name: "Permissions for Claude Code" }).waitFor(slow)
  const boxes = dialog.getByRole("checkbox")
  check(
    "permissions: one checkbox per toolset, all unticked",
    (await boxes.count()) === 7 && (await dialog.locator('[role="checkbox"][aria-checked="true"]').count()) === 0,
  )
  check(
    "permissions: each has its sentence",
    (await text(dialog)).includes("Create private tunnels and pause or stop tunnels.") &&
      (await text(dialog)).includes("Invite people to your teams."),
  )
  check(
    "permissions: says what needs no permission and what a hosted agent never gets",
    (await text(dialog)).includes("needs no permission here") &&
      (await text(dialog)).includes("never available to a hosted agent"),
  )
  check(
    "permissions: Save is off until something changes",
    await dialog.getByRole("button", { name: "Save" }).isDisabled(),
  )
  await dialog.getByRole("checkbox", { name: /Services and local devices/ }).click()
  await both("permissions", false)
  await dialog.getByRole("button", { name: "Save" }).click()
  await dialog.getByRole("heading", { name: /Allow Claude Code \(claude\.ai\) this too/ }).waitFor(slow)
  check(
    "confirm step: names what is being granted, nothing sent yet",
    (await text(dialog)).includes("Services and local devices") && state.calls.patch.length === 0,
  )
  await both("permissions-confirm", false)
  await dialog.getByRole("button", { name: "Allow", exact: true }).click()
  await dialog.waitFor({ state: "detached" })
  check(
    "grant: PATCH carries exactly the ticked toolsets",
    JSON.stringify(state.calls.patch.at(-1)) === JSON.stringify({ id: "c1", write_toolsets: ["network"] }),
    JSON.stringify(state.calls.patch),
  )
  await page.waitForFunction(() =>
    document.querySelector('[data-agent="c1"]')?.textContent?.includes("Read, and: Services and local devices"),
  )
  check("grant: the row shows the new access", true)
  check(
    "closing the dialog returns focus to Permissions",
    await page.evaluate(() => document.activeElement?.getAttribute("aria-label") === "Permissions of Claude Code"),
  )
  await page.getByRole("button", { name: "Permissions of Cursor" }).click()
  dialog = page.getByRole("dialog")
  await dialog.getByRole("heading", { name: "Permissions for Cursor" }).waitFor(slow)
  check(
    "permissions: held toolsets are ticked",
    (await dialog.locator('[role="checkbox"][aria-checked="true"]').count()) === 2,
  )
  await dialog.getByRole("checkbox", { name: /Tunnels/ }).click()
  await dialog.getByRole("button", { name: "Save" }).click()
  await dialog.waitFor({ state: "detached" })
  check(
    "taking a toolset back saves at once, without a confirm step",
    JSON.stringify(state.calls.patch.at(-1)) === JSON.stringify({ id: "c2", write_toolsets: ["machines"] }),
    JSON.stringify(state.calls.patch.at(-1)),
  )

  // 5. Disconnect.
  await page.getByRole("button", { name: "Disconnect chatgpt.com" }).click()
  const alert = page.getByRole("alertdialog")
  await alert.waitFor(slow)
  check("disconnect: says the next call is refused", (await text(alert)).includes("Its next call is refused"))
  await both("disconnect-confirm", false)
  await alert.getByRole("button", { name: "Cancel" }).click()
  check(
    "disconnect: cancel changes nothing",
    state.calls.delete.length === 0 && (await page.locator("[data-agent]").count()) === 3,
  )
  await page.getByRole("button", { name: "Disconnect chatgpt.com" }).click()
  await alert.getByRole("button", { name: "Disconnect" }).click()
  await alert.waitFor({ state: "detached" })
  await page.waitForFunction(() => !document.querySelector('[data-agent="c3"]'), null, slow)
  check(
    "disconnect: DELETE sent and the row is gone",
    state.calls.delete.join() === "c3" && (await page.locator("[data-agent]").count()) === 2,
  )

  // 6. The approval page, in every state.
  state.approvals = {
    ap_pending: approval("ap_pending", "pending"),
    ap_deny: approval("ap_deny", "pending", {
      tool: "tunnel_delete",
      arguments: { workspace: "personal", tunnel: "tunnel_1" },
    }),
    ap_approved: approval("ap_approved", "approved"),
    ap_expired: approval("ap_expired", "expired", { expires_at: minutes(-5) }),
    ap_late: approval("ap_late", "pending", { expires_at: minutes(-1) }),
    ap_denied: approval("ap_denied", "denied"),
    ap_used: approval("ap_used", "used"),
  }
  const approvalPage = (id) => page.goto(`${origin}/settings/agents/approvals/${id}`, { timeout: 120_000 })
  await approvalPage("ap_pending")
  await page.getByRole("heading", { name: "Delete a tunnel" }).waitFor(slow)
  const body = await text(page.locator("main").last())
  check(
    "approval: the agent, the tool and the exact arguments",
    body.includes("Cursor") &&
      body.includes("tunnel_delete") &&
      body.includes("workspace") &&
      body.includes("personal"),
  )
  check("approval: a long value is shown whole, not cut", body.includes(longValue))
  check("approval: when it expires", /Expires\s+in/i.test(body), body.slice(0, 200))
  check("approval: says approving lets this one call run once", body.includes("run this one call, once"))
  check(
    "approval: Approve once and Deny",
    (await page.getByRole("button", { name: "Approve once" }).count()) === 1 &&
      (await page.getByRole("button", { name: "Deny" }).count()) === 1,
  )
  await both("approval-pending")
  await page.getByRole("button", { name: "Approve once" }).click()
  await page.getByText("Tell the agent to try again").waitFor(slow)
  check(
    "approval: approve POSTs once and says what happens next",
    state.calls.approve.join() === "ap_pending" &&
      (await page.getByRole("button", { name: "Approve once" }).count()) === 0,
  )
  await both("approval-approved")
  await approvalPage("ap_deny")
  await page.getByRole("heading", { name: "Delete a tunnel" }).waitFor(slow)
  await page.getByRole("button", { name: "Deny" }).click()
  await page.getByText("Denied. The agent can't run this call.").waitFor(slow)
  check("approval: deny POSTs and says it was denied", state.calls.deny.join() === "ap_deny")
  await approvalPage("ap_expired")
  await page.getByText("This approval expired").waitFor(slow)
  check(
    "approval: expired has no buttons to decide",
    (await page.getByRole("button", { name: "Approve once" }).count()) === 0,
  )
  await both("approval-expired")
  await approvalPage("ap_late")
  await page.getByText("This approval expired").waitFor(slow)
  check(
    "approval: a pending one past its time reads as expired",
    (await page.getByRole("button", { name: "Approve once" }).count()) === 0,
  )
  await approvalPage("ap_denied")
  await page.getByText("Denied. The agent can't run this call.").waitFor(slow)
  await approvalPage("ap_used")
  await page.getByText("Approved, and the agent has already run it once.").waitFor(slow)
  check("approval: denied and used each say so", true)
  await approvalPage("ap_approved")
  await page.getByText("Tell the agent to try again").waitFor(slow)
  await approvalPage("ap_missing")
  await page.getByRole("heading", { name: "Approval not found" }).waitFor(slow)
  check("approval: an unknown link says not found", true)
  await both("approval-not-found")

  // 7. Activity: the area exists and each event reads in words.
  await page.goto(`${origin}/logs?area=agents`, { timeout: 120_000 })
  await page.getByText("Connected Claude Code").first().waitFor(slow)
  const rows = await page.locator("[data-log-row]").allInnerTexts()
  const joined = rows.join("\n")
  check("activity: the area filter reads AI agents", (await page.getByText("AI agents").count()) >= 1)
  check(
    "activity: a hosted call in words",
    joined.includes("Cursor used Delete a tunnel (succeeded, hosted)"),
    joined.slice(0, 300),
  )
  check(
    "activity: a local call in words",
    joined.includes("Claude Code used Change a machine (succeeded, on your computer)"),
  )
  check("activity: a denied call in words", joined.includes("Claude Code used Delete a tunnel (denied, hosted)"))
  check(
    "activity: approvals",
    joined.includes("Approval needed: Delete a tunnel") &&
      joined.includes("Approved Delete a tunnel") &&
      joined.includes("Ran Delete a tunnel with your approval"),
  )
  check("activity: a grant change", joined.includes("Allowed Cursor (cursor.com): Machines, Tunnels"))
  check("activity: a connection", joined.includes("Connected Claude Code"))
  await both("activity-agents", false)
  await page.locator("[data-log-row]").first().getByRole("button").click()
  check("activity: the row opens the existing details", (await page.getByText("duration_ms").count()) >= 1)
  if (state.unstubbed.size) console.log("unstubbed reads:", [...state.unstubbed].join(", "))
} catch (error) {
  check("check ran to the end", false, String(error).split("\n")[0])
  if (page && shots) await page.screenshot({ path: `${shots}/agents-failure.png`, fullPage: true }).catch(() => {})
  if (state.unstubbed.size) console.log("unstubbed reads:", [...state.unstubbed].join(", "))
} finally {
  await browser?.close()
  next.kill("SIGTERM")
  api.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
