// Headless check that what the user enters on a page's static shell survives the server page that replaces it.
// On a client navigation Next renders the page's static shell (WithSession's Suspense fallback) while the server
// renders; React then replaces the shell's tree (it never reconciles a fallback with its content), so plain
// `useState` would be lost (lib/use-shell-state.tsx keeps it). Only pages with a `WithSession` leaf show such
// a shell (tunnels, terminals, config, activity, files, recipes list, [name], [name]/edit,
// and every page under /machines/[machineId]/ via the machine layout's own leaf); the
// Files shell has no machine picked (its Inbox filename filter needs one), so it has no case. For each case:
// hold the page and every control-plane read (they wait on a promise: no sleeping), push the target on the
// client, enter state on the SHELL (the live tree stays interactive throughout), release, and assert the server
// page has the same state. The server releases a held render by itself after ~3 s, so everything between the
// push and the release stays event-driven and scoped to the shell's own tree (whole-page quiescence can outlast
// the hold on a cold profile). Case routes stay unprefetched: a fresh prefetch entry would render at once
// instead of suspending, so every push shows a shell. A machine's page has no case: its shell comes with the page itself, and on a
// click the server reads nothing that would keep it on screen.
// The run starts with failing reads, so only static shells cache and every push suspends.
// It runs the BUILT console (`NEXT_DIST_DIR=<dir> bun run build`, then this) against a fixture control plane, so no
// WorkOS sign-in and no live account is needed.
// usage: PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] [NEXT_DIST_DIR=.next] [APP_PORT=3199] [FIXTURE_PORT=3198]
//        [ONLY=<substring of a case name>] node scripts/check-shell-state.mjs
import { spawn } from "node:child_process"
import http from "node:http"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const APP_PORT = Number(process.env.APP_PORT ?? 3199)
const FIXTURE_PORT = Number(process.env.FIXTURE_PORT ?? 3198)
const ORIGIN = `http://127.0.0.1:${APP_PORT}`
if (!process.env.PW_CHROMIUM) throw new Error("PW_CHROMIUM is not set; see the header of check-shell-state.mjs")

// ---- fixture control plane ----------------------------------------------------------------------
// The run starts failing every data read, so only the static shells cache: a push then suspends on the held
// render instead of showing a fully prefetched page at once. Reads start working once the shells are warm.
let failing = true
const world = { hold: null } // a promise every control-plane read waits for while a case runs
const empty = { items: [], total: 0, pagination: { limit: 10, offset: 0, total: 0, next_offset: null } }
// Validated with checkResponse("GET", "machines/m1" | "machines?…" | "workspaces/personal/tags", …).
const machineFixture = {
  ownership: "x",
  id: "m1",
  environment_id: "x",
  alias: "web-1",
  platform: "x",
  architecture: "x",
  workspace_root: "x",
  state: "x",
  seat_state: "x",
  public_identity_key: "x",
  can_manage: true,
  can_maintain: true,
  shared: true,
  online: true,
  network_approved: true,
  permissions: ["x"],
  installation_generation: 1,
  runtime_versions: {},
  capabilities: {
    file_receive: { configured: true, observed: true },
    tunnel_host: { configured: true, observed: true },
    terminal_host: { configured: true, observed: true },
    session_host: { configured: true, observed: true },
    keep_awake: { configured: true, observed: true },
    environment_injection: { configured: true, observed: true },
  },
  availability: {
    schema: "x",
    desired_mode: "x",
    desired_version: 1,
    observed_version: 1,
    status: "x",
    update_rollbacks: 1,
    update_health: "x",
  },
  runtime_diagnostics: {
    worker_generation: 1,
    worker_service_scope: "x",
    connector_state: "x",
    connector_generation: 1,
  },
  machine_capabilities: {
    schema: "x",
    desired: { terminal: true, managed_ssh: true, file_receive: true, tunnel_manage: true },
    desired_version: 1,
    applied: { terminal: true, managed_ssh: true, file_receive: true, tunnel_manage: true },
    applied_version: 1,
    status: "x",
  },
  owner_account: "u",
}
// A live temporary tunnel on the fixture machine, so Tunnels renders its list (with search and
// its Filter) instead of its empty state. Validated with checkResponse("GET", "tunnels?…"); the deadline is an hour out so the lease reads as live.
const temporaryFixture = {
  schema: "x",
  kind: "x",
  id: "tunnel_p1",
  account_id: "x",
  name: "demo-1",
  desired_state: "active",
  access_mode: "private",
  generation: 1,
  etag: "x",
  stable_endpoint_id: "x",
  stable_endpoint: "https://demo-1.example.test",
  created_by_host_id: "m1",
  created_by_actor_id: "x",
  summary_code: "x",
  created_at: "2026-11-20T02:30:00.000Z",
  updated_at: "2026-11-20T02:30:00.000Z",
  target: { scheme: "x", address: "x" },
  lease: {
    owner_session_id: "x",
    owner_session_kind: "x",
    deadline: "2026-11-20T03:30:00.000Z",
    last_renewed_at: "2026-11-20T02:30:00.000Z",
    state: "ready",
    endpoint_state: "ready",
    route_id: "x",
  },
  domains: [
    {
      schema: "x",
      kind: "x",
      id: "x",
      account_id: "x",
      tunnel_id: "tunnel_p1",
      route_id: "x",
      hostname: "x",
      match_type: "x",
      state: "x",
      dns: { target: "x" },
      certificate: { state: "x" },
      generation: 1,
      etag: "x",
    },
  ],
}
function route(url) {
  const p = url.pathname
  if (p === "/v1/auth/csrf") return { csrf_token: "csrf-check" }
  if (p === "/v1/me")
    return {
      id: "u",
      email: "owner@example.test",
      display_name: "Owner",
      status: "active",
      role: "user",
      workos_subject: "wo_u",
    }
  if (p === "/v1/workspaces")
    return {
      items: [
        { id: "personal", name: "Personal", kind: "personal", role: "owner", default_access: { tunnels: "public" } },
        { id: "team", name: "Team", kind: "team", role: "owner", default_access: { tunnels: "public" } },
      ],
    }
  if (p === "/v1/client-configuration")
    return { purchase_consent: { version: "2026-11-19", text: "Start the service now." } }
  // ---- a fixture machine: the machine tab reads it and the workspace's tags, lists show it ----
  // Shapes generated from the documented responses (console/lib/api-sample.ts), so the boundary
  // check (lib/api-validate.ts) accepts them.
  if (p === "/v1/machines/m1") return machineFixture
  if (p === "/v1/machines")
    return { items: [machineFixture], total: 1, pagination: { limit: 50, offset: 0, total: 1, next_offset: null } }
  if (p.startsWith("/v1/workspaces/") && p.endsWith("/tags")) return { tags: [], can_edit: "x", policy_version: 1 }
  if (p === "/v1/tunnels/subdomain-availability")
    return { available: true, domain: "tunnel.example.test", subdomain: "x" }
  if (p === "/v1/tunnels") return { items: [temporaryFixture], total: 1, counts: { live: 1, paused: 0 } }
  return empty
}
const fixture = http.createServer(async (req, res) => {
  const url = new URL(req.url, `http://127.0.0.1:${FIXTURE_PORT}`)
  if (failing && url.pathname.startsWith("/v1/")) {
    res.writeHead(500, { "content-type": "application/json" })
    res.end(JSON.stringify({ error: { message: "shell-state fixture warming up", reference: "shell-state-warmup" } }))
    return
  }
  // Hold every control-plane read while a case runs: whatever the server page suspends on,
  // the shell stays until the case releases it (the server's own fetch timeout bounds the wait).
  if (url.pathname.startsWith("/v1/")) await world.hold
  // A save sent from the shell is answered once the server page is in its place.
  if (req.method === "POST") await new Promise((resolve) => setTimeout(resolve, 1500))
  res.writeHead(200, { "content-type": "application/json" })
  res.end(JSON.stringify({ data: route(url) }))
})
await new Promise((resolve) => fixture.listen(FIXTURE_PORT, "127.0.0.1", resolve))

const app = spawn("bun", ["x", "next", "start", "-p", String(APP_PORT), "-H", "127.0.0.1"], {
  env: {
    ...process.env,
    PAPERBOAT_SERVER_URL: `http://127.0.0.1:${FIXTURE_PORT}`,
    WORKOS_REDIRECT_URI: `${ORIGIN}/auth/callback`,
    NEXT_DIST_DIR: process.env.NEXT_DIST_DIR ?? ".next",
  },
  stdio: "ignore",
})
async function appUp() {
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(`${ORIGIN}/auth/sign-in`, { redirect: "manual" })).status < 500) return
    } catch {}
    await new Promise((r) => setTimeout(r, 500))
  }
  throw new Error("the console did not start; build it first (NEXT_DIST_DIR=<dir> bun run build)")
}

// ---- the cases: [name, path, what to enter on the shell, what the server page must still show, workspace, what the shell must show once entered] ---------
// Views are tabs (components/page-tabs.tsx); a loaded
// count joins the name ("Closed 0"), so match the label at the start.
const checked = (page, name) => page.getByRole("tab", { name: new RegExp(`^${name}`) }).first()
const pressed = async (page, name) => (await checked(page, name).getAttribute("aria-selected")) === "true"
const menu = (p) => p.getByRole("menu")
const clearSearch = async (p) => (await p.getByRole("button", { name: "Clear search" }).count()) > 0
// How to tell the shell from the server page: every page under (console)/, machine tabs included,
// shows WithSession's own scoped fallback (.shell-delay) while its Session suspends.
const shellDelay = {
  wait: (p) => p.waitForSelector(".shell-delay", { state: "attached", timeout: 15000 }),
  showing: (p) => p.locator(".shell-delay").count(),
  loaded: (p) => p.waitForFunction(() => !document.querySelector(".shell-delay"), null, { timeout: 30000 }),
}
// The field the user was typing in still has focus, with the caret where it was (after the last typed character).
const focusedIn = (p, placeholder, caret) =>
  p.evaluate(
    ([text, at]) =>
      document.activeElement?.getAttribute("placeholder") === text && document.activeElement.selectionStart === at,
    [placeholder, caret],
  )
const cases = [
  // First: a push to a route visited a few cases earlier reuses its revealed page and shows no shell, so keep the
  // other /logs case at least three routes away.
  [
    "Logs: an open filter menu",
    "/logs",
    async (p) => {
      if (await menu(p).count()) return
      await p.locator(".shell-delay").getByRole("button", { name: "Filter" }).click()
      // The popup renders after the click returns: wait, or the retry below would click again and close it.
      await menu(p)
        .waitFor({ timeout: 2000 })
        .catch(() => {})
    },
    // One menu, still open once the loaded page is in place.
    async (p) => (await menu(p).count()) === 1 && (await menu(p).isVisible()),
    undefined,
    async (p) => (await menu(p).count()) === 1,
  ],
  [
    "Tunnels: search text and the New tunnel dialog with its address",
    "/tunnels",
    async (p) => {
      await p.getByPlaceholder("Search tunnels").fill("api")
      if (!(await p.locator("#tunnel-address").count()))
        await p.getByRole("button", { name: "New tunnel" }).first().click()
      if (await p.locator("#tunnel-address").count()) await p.locator("#tunnel-address").fill("my-tunnel")
    },
    async (p) =>
      (await p.getByPlaceholder("Search tunnels").inputValue()) === "api" &&
      (await p.locator("#tunnel-address").inputValue()) === "my-tunnel",
    undefined,
    async (p) =>
      (await clearSearch(p)) &&
      (await p.locator("#tunnel-address").count()) > 0 &&
      (await p.locator("#tunnel-address").inputValue()) === "my-tunnel",
  ],
  [
    "Terminals: the Closed view and search text",
    "/terminals",
    async (p) => {
      await checked(p, "Closed").click()
      await p.getByPlaceholder("Search terminals").fill("build")
    },
    async (p) =>
      (await pressed(p, "Closed")) &&
      (await p.getByPlaceholder("Search terminals").inputValue()) === "build" &&
      (await focusedIn(p, "Search terminals", 5)),
    undefined,
    async (p) => (await pressed(p, "Closed")) && (await clearSearch(p)),
  ],
  [
    "Config sync: search text",
    "/config",
    async (p) => p.getByPlaceholder("Search machines").fill("laptop"),
    async (p) =>
      (await p.getByPlaceholder("Search machines").inputValue()) === "laptop" &&
      (await focusedIn(p, "Search machines", 6)),
    undefined,
    async (p) => clearSearch(p),
  ],
  [
    "Logs: the Streaming view (the filters live in the URL)",
    "/logs",
    async (p) => checked(p, "Streaming").click(),
    async (p) => pressed(p, "Streaming"),
    "team", // the Streaming view is only offered to a team owner/admin/auditor
    async (p) => pressed(p, "Streaming"),
  ],
  [
    "Config sync: a dialog saved on the shell closes on the page that replaces it",
    "/config",
    async (p) => {
      if (await p.getByRole("button", { name: "Connecting…" }).count()) return
      if (!(await p.locator("#repository-url").count()))
        await p.locator(".shell-delay").getByRole("button", { name: "Connect", exact: true }).click()
      await p.locator("#repository-url").fill("https://git.example.test/dotfiles.git")
      await p.getByRole("dialog").getByRole("button", { name: "Connect", exact: true }).click()
    },
    async (p) => {
      if (!(await p.getByRole("dialog").count())) throw new Error("the dialog closed before its save was answered")
      await p.getByRole("dialog").waitFor({ state: "detached", timeout: 3000 })
      return p.getByRole("heading", { name: "Repositories" }).first().isVisible()
    },
    undefined,
    async (p) => (await p.getByRole("button", { name: "Connecting…" }).count()) > 0,
  ],
  [
    "Command palette: open with its text",
    "/tunnels",
    async (p) => {
      if (!(await p.getByPlaceholder("Search or run a command").count())) {
        // Ctrl K does nothing until the header has hydrated: the key's name (Ctrl K) is rendered only then.
        await p.waitForFunction(
          () =>
            /Mac|iPhone|iPad/.test(navigator.platform) ||
            [...document.querySelectorAll('button[aria-label="Search"] kbd')].some(
              (key) => key.textContent === "Ctrl K",
            ),
        )
        await p.keyboard.press("Control+k")
      }
      if (await p.getByPlaceholder("Search or run a command").count())
        await p.getByPlaceholder("Search or run a command").fill("netw")
    },
    async (p) =>
      (await p.getByPlaceholder("Search or run a command").count()) > 0 &&
      (await p.getByPlaceholder("Search or run a command").inputValue()) === "netw",
    undefined,
    async (p) =>
      (await p.getByPlaceholder("Search or run a command").count()) > 0 &&
      (await p.getByPlaceholder("Search or run a command").inputValue()) === "netw",
  ],
]

const results = []
let browser
try {
  await appUp()
  browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
  const context = await browser.newContext({ viewport: { width: 1280, height: 1000 } })
  await context.addCookies([{ name: "pb-dev-session", value: "fixture-session", url: ORIGIN }])
  // On a click the server reads nothing, so the page itself is held as well as the reads.
  await context.route("**/*", async (route) => {
    if (route.request().headers().rsc) await world.hold
    await route.continue().catch(() => {})
  })
  const page = await context.newPage()
  const errors = []
  page.on("pageerror", (error) => errors.push(String(error).slice(0, 80)))
  // React attaches to an element when it hydrates it; typing lands in React only past that.
  // Quiescence (no newly hydrated element between polls) means every boundary is interactive.
  const settled = (timeout) =>
    page.waitForFunction(
      () => {
        const n = [...document.querySelectorAll("button, input, select, textarea, a")].filter((el) =>
          Object.keys(el).some((k) => k.startsWith("__react")),
        ).length
        const last = window.__shellSettledCount ?? -1
        window.__shellSettledCount = n
        return n > 0 && n === last
      },
      null,
      { timeout, polling: 250 },
    )
  // Ready when the shell's own tree stops gaining hydrated elements: the shell is small and hydrates
  // as one, so this resolves as soon as its controls take input. Whole-page quiescence would also wait
  // on the chrome around the shell and can outlast the server's ~3 s hold on a cold profile; hidden
  // prerendered copies in the DOM are skipped by checking what is actually drawn.
  const shellReady = (timeout) =>
    page.waitForFunction(
      () => {
        const root = [...document.querySelectorAll(".shell-delay")].find((el) => el.getClientRects().length > 0)
        if (!root) return false
        const n = [root, ...root.querySelectorAll("button, input, select, textarea, a")].filter((el) =>
          Object.keys(el).some((k) => k.startsWith("__react")),
        ).length
        const last = root.__shellReadyCount ?? -1
        root.__shellReadyCount = n
        return n > 0 && n === last
      },
      null,
      { timeout, polling: 100 },
    )
  // Warm the browser's JS cache once, unheld: a cold profile hydrates slower than the fixture
  // can hold a render, so the first held shell would swap before it is interactive.
  await page.goto(`${ORIGIN}/account`, { waitUntil: "commit" })
  await settled(60000)
  failing = false // reads work from here on
  // Prime the team workspace the /logs case's Streaming view needs in the cache.
  await page.evaluate(() => window.next.router.push("/team"))
  await settled(60000)
  for (const [name, path, enter, survived, workspace, entered, shell = shellDelay] of cases) {
    if (process.env.ONLY && !name.includes(process.env.ONLY)) continue
    // A cold server or a loaded host can stall a navigation past the server's ~3 s hold, leaving no
    // shell to enter on: one fresh re-push with a new hold recovers, the page being warm by then. A
    // genuinely broken shell fails every attempt the same way, so the check still fails without the fix.
    let first
    for (let attempt = 0; ; attempt++) {
      let release
      let released = false
      try {
        await context.addCookies([{ name: "pb-workspace", value: workspace ?? "personal", url: ORIGIN }])
        world.hold = new Promise((resolve) => (release = resolve))
        // A client navigation: the live tree renders the cached static shell at once and stays
        // interactive while the held server render streams in.
        await page.evaluate((to) => window.next.router.push(to), path)
        await shell.wait(page)
        // The shell streams before it hydrates: wait only on the shell's own tree, not the whole page.
        // Playwright's actions wait for visibility themselves (the shell reveals itself 300 ms in),
        // so no fixed sleep; the entered check below retries if a type landed before hydration.
        await shellReady(20000)
        await enter(page)
        // Typing before the shell hydrates is silently lost; once more once it settles.
        if ((await shell.showing(page)) && !(await entered(page).catch(() => false))) {
          await shellReady(20000)
          await enter(page)
        }
        if (!(await shell.showing(page)))
          throw new Error("the server page had already replaced the shell: the state was not entered on the shell")
        release()
        released = true
        await shell.loaded(page)
        await page.waitForTimeout(300)
        if (!(await survived(page)))
          throw new Error("the state entered on the shell was lost when the server page replaced it")
        results.push([true, name])
        break
      } catch (error) {
        // Unblock whatever the failed attempt left hanging before trying again (releasing twice is a no-op).
        try {
          release()
        } catch {}
        const why = String(error.message ?? error).split("\n")[0]
        // Once released the page is loaded: a second push to it would show no shell and hide this failure.
        if (released || attempt > 0) {
          results.push([false, `${name}  (${first ? `${first}; again: ` : ""}${why})`])
          break
        }
        first = why // No loaded page yet: try once more instead of failing the run.
      }
    }
  }
  if (errors.length) results.push([false, `page errors: ${errors.join(" | ")}`])
} finally {
  await browser?.close()
  app.kill()
  fixture.close()
}
for (const [ok, name] of results) console.log(`${ok ? "PASS" : "FAIL"}  ${name}`)
const failed = results.filter(([ok]) => !ok).length
console.log(`${results.length - failed}/${results.length} passed`)
process.exit(failed || !results.length ? 1 : 0)
