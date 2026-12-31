// Browser check for the header's Requests: the bell shows only while something waits, counts come from the servers'
// totals, each list pages 10 at a time, and Accept/Decline answer inline. The three sources are stubbed in the tab
// (13 file requests, 1 invitation, 2 machine requests of a stubbed team the account administers); nothing on the
// server changes.
//   STATE=<storage state of any signed-in account> CHROME=<Chromium> CONSOLE_ORIGIN=<console origin> node check-requests-menu.mjs
import { chromium } from "playwright-core"

const { STATE, CHROME, CONSOLE_ORIGIN: origin } = process.env
for (const [name, value] of Object.entries({ STATE, CHROME, CONSOLE_ORIGIN: origin }))
  if (!value) throw new Error(`${name} is not set; see the header of check-requests-menu.mjs`)

let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const json = (route, data) => route.fulfill({ contentType: "application/json", body: JSON.stringify({ data }) })

const state = { files: 13, invitations: 1, machines: ["m-one", "m-two"], answers: [] }
const fileRequest = (index) => ({
  stored: index <= 2,
  stored_uploaded: index <= 2,
  batch_id: `batch-${index}`,
  manifest_digest: "digest",
  total_bytes: 2048,
  committed_bytes: index <= 2 ? 2048 : 0,
  request_id: `req-${index}`,
  team_id: "stubteam",
  sender_account: "acct-other",
  recipient_account: "me",
  source_machine_id: "src",
  source_machine_name: "laptop",
  destination_machine_id: "dst",
  destination_machine_name: "build box",
  file_count: index,
  status: "pending",
  decision_generation: 1,
  expires_at: new Date(Date.now() + 86_400_000).toISOString(),
})
const invitation = () => ({
  invitation_id: "inv-1",
  generation: 1,
  display_name: "Me",
  created_at: new Date().toISOString(),
  last_sent_at: null,
  from_directory: true,
  delivery_state: "sent",
  team_id: "stubteam",
  account_id: "me",
  role: "member",
  state: "pending",
  created_by: "acct-other",
  email: "me@example.test",
  created_by_email: "owner@example.test",
  expires_at: new Date(Date.now() + 86_400_000).toISOString(),
})
const paged = (rows, params) => {
  const offset = Number(params.get("offset") ?? 0),
    limit = Number(params.get("limit") ?? 50)
  const next = offset + limit < rows.length ? offset + limit : null
  return {
    rows: rows.slice(offset, offset + limit),
    pagination: { limit, offset, total: rows.length, next_offset: next },
  }
}

const browser = await chromium.launch({ executablePath: CHROME })
const ctx = await browser.newContext({ storageState: STATE, viewport: { width: 1280, height: 900 } })
const page = await ctx.newPage()
// The server renders the page with the account's own workspaces, fresh for 5 minutes, so the tab would not ask for them and
// never see the stubbed team. With its clock 6 minutes ahead they are stale, and it reads them again as it opens.
await page.addInitScript(() => {
  const now = Date.now
  Date.now = () => now() + 6 * 60_000
})
await ctx.route("**/api/v1/**", async (route) => {
  const url = new URL(route.request().url())
  const path = url.pathname.replace("/api/v1/", "")
  const method = route.request().method()
  // No operator announcement: they have their own check (check-announcements.ts) and must not change these counts.
  if (path === "announcements" && method === "GET") return json(route, { banner: null, notices: [], unread: 0 })
  if (path === "team-inbox/requests" && method === "GET") {
    const all = Array.from({ length: state.files }, (_, i) => fileRequest(i + 1))
    const { rows, pagination } = paged(all, url.searchParams)
    return json(route, { items: rows, total: pagination.total, pagination })
  }
  const decide = path.match(/^team-inbox\/requests\/(req-\d+)\/(approve|decline)$/)
  if (decide && method === "POST") {
    ;(state.files--, state.answers.push(`${decide[1]} ${decide[2]}`))
    return json(route, {})
  }
  if (path === "team-invitations" && method === "GET") {
    const { rows, pagination } = paged(Array.from({ length: state.invitations }, invitation), url.searchParams)
    return json(route, { items: rows, total: pagination.total, pagination })
  }
  const answer = path.match(/^team-invitations\/inv-1\/(accept|decline)$/)
  if (answer && method === "POST") {
    ;(state.invitations--, state.answers.push(`inv-1 ${answer[1]}`))
    return json(route, {})
  }
  if (path === "workspaces" && method === "GET") {
    const real = await (await route.fetch()).json()
    real.data.items = [
      ...real.data.items.filter((w) => w.id !== "stubteam"),
      { id: "stubteam", name: "stubteam", kind: "team", role: "admin", default_access: { tunnels: "public" } },
    ]
    return route.fulfill({ contentType: "application/json", body: JSON.stringify(real) })
  }
  if (path === "teams/stubteam" && method === "GET")
    return json(route, {
      team_id: "stubteam",
      display_name: "Stub team",
      generation: 1,
      role: "admin",
      env_status: "ready",
      owner_account: "acct-other",
      deleted: false,
      suspended: false,
      member_count: 2,
      grant_count: 0,
      machine_count: 0,
      machine_requests: state.machines.map((id) => ({
        machine_id: id,
        alias: id,
        requested_by: "acct-other",
        state: "pending",
        requested_at: new Date().toISOString(),
      })),
    })
  if (path === "teams/stubteam/machines" && method === "POST") {
    const body = route.request().postDataJSON()
    state.machines = state.machines.filter((id) => id !== body.machine_id)
    state.answers.push(`${body.machine_id} ${body.action}`)
    return json(route, { team_id: "stubteam", generation: 2 })
  }
  return route.continue()
})

const bell = page.getByRole("button", { name: /^Requests, \d+ waiting$/ })
const refresh = async () => page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")))
// The stub records an answer when its request arrives; the page's own text can change before that (G-42 2026-12-03 read "inv-1 decline" for the machine's Accept).
const waitAnswer = async (answer) => {
  for (let i = 0; i < 150 && state.answers.at(-1) !== answer; i++) await page.waitForTimeout(100)
}
const waitBell = async (text) =>
  bell
    .filter({ hasText: text })
    .waitFor({ timeout: 40000 })
    .then(
      () => true,
      () => false,
    )

;((state.files = 0), (state.invitations = 0), (state.machines = []))
await page.goto(`${origin}/`, { waitUntil: "networkidle" })
const plainBell = page.getByRole("button", { name: "Requests", exact: true })
log(
  (await bell.count()) === 0 && (await plainBell.count()) === 1,
  "the bell is there, with no badge, while nothing waits",
)

// Reload with things waiting.
;((state.files = 13), (state.invitations = 1), (state.machines = ["m-one", "m-two"]))
await page.goto(`${origin}/`, { waitUntil: "networkidle" })
log(await waitBell("16"), "bell counts every source's total (13 + 1 + 2)")

await bell.click()
const tab = (name) => page.getByRole("tab", { name })
log(
  (await tab(/^Files 13$/).count()) === 1 &&
    (await tab(/^Invitations 1$/).count()) === 1 &&
    (await tab(/^Machines 2$/).count()) === 1,
  "one tab per kind with its own count",
)
const pop = page.locator("[data-slot=popover-content]")
const rows = () => pop.getByRole("button", { name: "Accept" }).count()
log((await rows()) === 10, "Files page 1 lists 10 requests", String(await rows()))
log(
  await pop.getByText("Encrypted file", { exact: true }).isVisible(),
  "a stored (offline) request is listed like the others",
)
log(await pop.getByText("1–10 of 13").isVisible(), "pager reads 1–10 of 13")
await pop.getByRole("button", { name: "Next" }).click()
// the pager text turns over at once while the rows still show the previous page (placeholderData): wait for the row
await pop
  .getByText("11 files")
  .waitFor({ timeout: 10000 })
  .catch(() => {})
log((await rows()) === 3 && (await pop.getByText("11 files").isVisible()), "Next shows requests 11–13")

await pop.getByRole("button", { name: "Accept" }).first().click()
await page
  .getByText("Accepted")
  .waitFor({ timeout: 10000 })
  .catch(() => {})
log(state.answers.at(-1) === "req-11 approve", "Accept approves that request", state.answers.at(-1))
log(await waitBell("15"), "count drops to 15 after the answer")

await tab(/^Invitations 1$/).click()
log(await pop.getByText("Join stubteam as member").isVisible(), "invitation reads 'Join stubteam as member'")
log(
  (await pop.getByText("Your company added you").isVisible()) && !(await pop.getByText("Invited by").count()),
  "an invitation of the company's directory names nobody as the inviter",
)
await pop.getByRole("button", { name: "Decline" }).first().click()
await waitAnswer("inv-1 decline")
log(state.answers.at(-1) === "inv-1 decline", "Decline declines the invitation", state.answers.at(-1))

await tab(/^Machines 2$/).click()
log(await pop.getByText("m-one").first().isVisible(), "machine request names the machine and team")
await pop.getByRole("button", { name: "Accept" }).first().click()
await waitAnswer("m-one approve")
log(state.answers.at(-1) === "m-one approve", "Accept approves the machine", state.answers.at(-1))

// Answer the rest: the bell goes away when nothing waits.
;((state.files = 0), (state.machines = []))
await page.keyboard.press("Escape")
await refresh()
await page.reload({ waitUntil: "networkidle" })
log((await bell.count()) === 0 && (await plainBell.count()) === 1, "the badge is gone again when nothing waits")

await browser.close()
process.exit(failed ? 1 : 0)
