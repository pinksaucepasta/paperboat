// A server without billing never speaks of plans: every page, the machine page, the usual dialogs and the command palette,
// against scripts/pages-stub.mjs with the self-hosted feature list (cookie pb-stub=selfhost). Fails on any plan word, on
// servers called Paperboat's, and on any request to our usage statistics. The console must run with
//   PAPERBOAT_POSTHOG_KEY=phc_check PAPERBOAT_POSTHOG_HOST=https://stats.example.test
// (the run on the hosted feature list at the end proves they are set), then:
//   ORIGIN=<console on the stub> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] node scripts/check-selfhost-words.mjs
import { longMachine } from "./pages-stub.mjs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://127.0.0.1:3171"

const banned = [
  /\b(billing|upgrade[ds]?|included|invoices?|seats?|stripe|plans?)\b/i,
  /\b(Pro|Free)\b/,
  /Paperboat[’']s (relays?|regions?|servers?)|Served from Paperboat|Server[’']s nodes|Share usage statistics|Nodes of others|Other accounts|^File transfers$/,
]
const ours = ["stats.example.test"]
/** Another company's plan, in the steps to connect its agent. */
const theirs = /Business, Enterprise or Edu plan/g

const machineTabs = [
  "",
  "/terminals",
  "/tunnels",
  "/services",
  "/files",
  "/environment",
  "/config",
  "/usage",
  "/logs",
  "/recordings",
]
const personal = [
  "/",
  ...machineTabs.map((tab) => `/machines/m4${tab}`),
  // The machine with a real length of name and ID (scripts/pages-stub.mjs).
  ...machineTabs.map((tab) => `/machines/${longMachine}${tab}`),
  "/logs?view=network",
  "/settings/agents",
  "/terminals",
  "/tunnels",
  "/files",
  "/recipes",
  "/environment",
  "/environment/vaults",
  "/environment/settings",
  "/config",
  "/network/domains",
  "/network/regions",
  "/usage",
  "/logs",
  "/team",
  "/access",
  "/access?tab=tokens",
  "/account",
  "/account/delete",
  "/billing",
  "/agents/authorize?request=req_1",
  "/cli/authorize?code=ABCD-2345",
]
const team = [
  "/",
  "/tunnels",
  "/usage",
  "/logs",
  "/team?team=acme",
  "/team?team=acme&tab=storage",
  "/team?team=acme&tab=settings",
  "/account/delete",
]

/** A dialog or menu to open: the page, its workspace and the clicks. */
const button = (page, name) => page.getByRole("button", { name }).filter({ visible: true }).first()
const inside = async (page) => {
  // Every menu of the open dialog: who can open it, expiry and the like.
  const menus = page.getByRole("dialog").locator("[aria-haspopup]")
  const seen = []
  for (let i = 0; i < (await menus.count()); i++) {
    if (!(await menus.nth(i).isVisible()) || (await menus.nth(i).isDisabled())) continue
    await menus.nth(i).click()
    seen.push(await page.locator("body").innerText())
    await page.keyboard.press("Escape")
  }
  return seen
}
const row = (page) => page.locator("[data-log-row] button").first().click()
const dialogs = [
  ["activity event", "/logs", "personal", row],
  ["connection", "/logs?view=network", "personal", row],
  [
    "publish a device",
    `/machines/${longMachine}/services`,
    "personal",
    async (page) => {
      await button(page, "New service").click()
      await button(page.getByRole("dialog"), "Device").click()
    },
  ],
  ["add region", "/network/regions", "personal", async (page) => button(page, "Add region").click()],
  ["add node", "/network/regions/eu", "personal", async (page) => button(page, "Add node").click()],
  ["new vault", "/environment/vaults", "personal", async (page) => button(page, "New vault").click()],
  ["add machine", "/", "personal", async (page) => button(page, "Add machine").click()],
  ["new tunnel", "/tunnels", "personal", async (page) => button(page, "New tunnel").click()],
  ["new team tunnel", "/tunnels", "acme", async (page) => button(page, "New tunnel").click()],
  ["invite", "/team?team=acme", "acme", async (page) => button(page, "Invite members").click()],
  [
    "share recording",
    "/terminals",
    "personal",
    async (page) => {
      await button(page, /^Recordings/)
        .or(page.getByRole("tab", { name: /^Recordings/ }))
        .first()
        .click()
      // The first row is still recording and cannot be shared.
      await page
        .getByRole("button", { name: /^Actions for / })
        .filter({ visible: true })
        .nth(1)
        .click()
      await page.getByRole("menuitem", { name: "Share" }).click()
    },
  ],
]

const browser = await chromium.launch(process.env.PW_CHROMIUM ? { executablePath: process.env.PW_CHROMIUM } : {})
let failed = 0
const fail = (where, what) => {
  failed++
  console.log(`FAIL  ${where}: ${what}`)
}
/**
 * Text of a details list, table cell, heading or button on more than one line, at 1280 and 360 px: in the open dialog
 * where there is one. Sentences people read whole say so with data-sentence.
 */
const wrappedLines = async (page) => {
  const found = []
  for (const width of [1280, 360]) {
    await page.setViewportSize({ width, height: 1000 })
    await page.waitForTimeout(300)
    const wrapped = await page.evaluate(() => {
      const open = [...document.querySelectorAll("[role=dialog], [role=alertdialog]")].filter((d) =>
        d.checkVisibility(),
      )
      const root = open.at(-1) ?? document.body
      /** The text rectangles of each box that lays out lines: stacked names and addresses are boxes of their own. */
      const boxes = new Map()
      for (const target of root.querySelectorAll("dt, dd, th, td, h1, h2, h3, button")) {
        const texts = document.createTreeWalker(target, NodeFilter.SHOW_TEXT)
        for (let node; (node = texts.nextNode());) {
          const parent = node.parentElement
          if (!node.data.trim() || !parent.checkVisibility() || parent.closest("[data-sentence], .sr-only")) continue
          let box = parent
          while (/^(inline|contents)/.test(getComputedStyle(box).display)) box = box.parentElement
          const range = document.createRange()
          range.selectNodeContents(node)
          const rects = boxes.get(box) ?? []
          rects.push(...[...range.getClientRects()].filter((r) => r.width > 1 && r.height > 1))
          boxes.set(box, rects)
        }
      }
      return [...boxes]
        .filter(([, rects]) => {
          let lines = 0
          let bottom = -Infinity
          for (const r of rects.sort((a, b) => a.top - b.top)) {
            if (r.top > bottom - r.height / 2) lines++
            bottom = Math.max(bottom, r.bottom)
          }
          return lines > 1
        })
        .map(([box]) => box.textContent.trim().slice(0, 80))
    })
    found.push(...new Set(wrapped.map((text) => `"${text}" wraps at ${width}`)))
  }
  await page.setViewportSize({ width: 1440, height: 1000 })
  return found
}
const read = (where, text) => {
  const lines = text.replace(theirs, "").split("\n")
  for (const line of lines) if (banned.some((word) => word.test(line))) fail(where, `"${line.trim().slice(0, 160)}"`)
}
const open = async (path, workspace, stub = "selfhost", sent = (url) => fail(path, `sent to us: ${url}`)) => {
  const context = await browser.newContext({ viewport: { width: 1440, height: 1000 }, reducedMotion: "reduce" })
  context.on("request", (request) => ours.includes(new URL(request.url()).hostname) && sent(request.url()))
  await context.addCookies([
    { name: "pb-stub", value: stub, url: origin },
    { name: "pb-dev-session", value: "rows", url: origin },
    { name: "pb-workspace", value: workspace, url: origin },
  ])
  const page = await context.newPage()
  page.setDefaultTimeout(30_000)
  await page.goto(origin + path, { timeout: 90_000 })
  await page.waitForLoadState("networkidle").catch(() => {})
  await page.waitForTimeout(500)
  return page
}
const look = async (where, path, workspace, act) => {
  try {
    const page = await open(path, workspace)
    const texts = []
    if (act) {
      await act(page)
      await page.getByRole("dialog").first().waitFor()
      await page.waitForTimeout(500)
      texts.push(...(await inside(page)))
    }
    texts.push(await page.locator("body").innerText())
    if (texts.at(-1).trim().length < 20) fail(where, "the page is empty")
    read(where, texts.join("\n"))
    for (const what of await wrappedLines(page)) fail(where, what)
    await page.context().close()
  } catch (error) {
    fail(where, `did not open: ${error.message.split("\n")[0]}`)
  }
}

for (const path of personal) await look(path, path, "personal")
for (const path of team) await look(`${path} (team)`, path, "acme")
for (const [name, path, workspace, act] of dialogs) await look(name, path, workspace, act)
// The command palette: what it lists, and what it finds for the words a server with plans would answer.
for (const typed of ["", "bill", "plan", "upgrade", "seat", "invoice"]) {
  await look(`command palette "${typed}"`, "/", "personal", async (page) => {
    // Ctrl K does nothing until the header has hydrated: the key's name (Ctrl K) is rendered only then.
    await page.waitForFunction(
      () =>
        /Mac|iPhone|iPad/.test(navigator.platform) ||
        [...document.querySelectorAll('button[aria-label="Search"] kbd')].some((key) => key.textContent === "Ctrl K"),
    )
    await page.keyboard.press("Control+k")
    await page.getByRole("dialog").waitFor()
    await page.keyboard.type(typed)
  })
}
/** An error thrown in the page and the page's own view: what reaches the two hosts. */
const reports = async (stub, sent) => {
  const page = await open("/account", "personal", stub, sent)
  await page.evaluate(() =>
    setTimeout(() => {
      throw new Error("reporting probe")
    }),
  )
  await page.waitForTimeout(3_000)
  const text = await page.locator("body").innerText()
  await page.context().close()
  return text
}
// Without a GitHub app an account is connected with an access token: the dialog, a refused token, the list after it, an
// account whose token ended, and the page pb opens. A team connects its
// repository with a read-only one.
try {
  const said = async (page, text) => (await page.locator("body").innerText()).includes(text)
  const connect = async (page, token) => {
    await page.getByLabel("Access token").fill(token)
    await button(page.getByRole("dialog").last(), /^Connect$/).click()
  }
  const page = await open("/config", "personal", "selfhost-nogithub")
  await button(page, "Connect account").click()
  const make = page
    .getByRole("button", { name: "Make a token on GitHub" })
    .or(page.getByRole("link", { name: "Make a token on GitHub" }))
  const target = await make.first().getAttribute("href")
  if (!target?.startsWith("https://github.example.test/settings/personal-access-tokens/new?"))
    fail("GitHub token", `the button opens ${target}`)
  if ((await page.getByLabel("Access token").getAttribute("type")) !== "password")
    fail("GitHub token", "it is readable")
  await connect(page, "ghp_classic")
  await page.getByRole("alert").filter({ hasText: "This is a classic token" }).waitFor()
  await connect(page, "github_pat_fixture")
  await page.getByRole("dialog").waitFor({ state: "detached" })
  await page.locator('[data-github="connected"]').filter({ hasText: "lisa-kern" }).waitFor()
  await button(page, "Connect a repository").click()
  await page.getByRole("option", { name: "lisa-kern/dotfiles" }).waitFor()
  await page.context().close()

  const ended = await open("/config", "personal")
  const row = ended.locator('[data-github="broken"]').filter({ hasText: "kern-studio" })
  await row.getByText("Access ended").waitFor()
  await row.getByRole("button", { name: "Reconnect" }).click()
  await ended.getByLabel("Access token").waitFor()
  await ended.context().close()

  const team = await open("/config", "acme")
  await team.getByText("Team repositories").first().waitFor()
  if (await said(team, "GitHub accounts")) fail("GitHub token", "a team shows GitHub accounts")
  await button(team, "Paste a new token").click()
  await team.getByRole("heading", { name: "New token for acme/server-config" }).waitFor()
  await connect(team, "github_pat_writes")
  await team.getByRole("alert").filter({ hasText: "This token can change the repository" }).waitFor()
  await connect(team, "github_pat_fixture")
  await team.getByRole("dialog").waitFor({ state: "detached" })
  await button(team, "Connect a repository").click()
  await team.getByLabel("Access token").waitFor()
  await team.context().close()

  const keyed = await open("/config", "acme")
  await keyed.getByRole("button", { name: "Actions for acme/dotfiles" }).click()
  await keyed.getByRole("menuitem", { name: "Remove" }).click()
  const tokens = keyed.getByRole("link", { name: "delete its key" })
  if ((await tokens.getAttribute("href")) !== "https://github.example.test/settings/personal-access-tokens")
    fail("GitHub token", "removing a repository does not lead to GitHub's tokens")
  await keyed.context().close()
  const leaving = await open("/team", "acme")
  await leaving
    .getByRole("button", { name: /^Actions for / })
    .last()
    .click()
  await leaving.getByRole("menuitem", { name: "Remove from team" }).click()
  await leaving.getByText("Their computer has the key to acme/dotfiles, acme/server-config.").waitFor()
  await leaving.context().close()

  // The server got its GitHub App: what was connected with a token says so, with one button for GitHub.
  for (const [workspace, row] of [
    ["personal", '[data-github="broken"]'],
    ["acme", '[data-team-repository="connected"]'],
  ]) {
    const changed = await open("/config", workspace, "selfhost-newapp")
    await changed.getByText("This server now signs in to GitHub.").first().waitFor()
    await Promise.all([
      changed.waitForRequest((request) => new URL(request.url()).host === "github.example.test"),
      changed.locator(row).first().getByRole("button", { name: "Connect GitHub" }).click(),
    ])
    await changed.context().close()
  }

  // Back from GitHub it goes on with the team's repository by itself, or says why it could not.
  const onward = await open("/github/callback?code=ok&state=s", "acme", "selfhost-newapp")
  await onward.getByText("The team’s repository acme/dotfiles is connected again.").waitFor()
  await onward.context().close()
  const refused = await open("/github/callback?code=invisible&state=s", "acme", "selfhost-newapp")
  await refused.getByRole("heading", { name: "acme/server-config is not connected yet" }).waitFor()
  await refused.getByText("GitHub does not give the Paperboat app access to this repository.").waitFor()
  await refused.context().close()

  const pb = await open("/github/connect?link=link_1#fixture", "personal")
  await button(pb, "Approve").click()
  await connect(pb, "github_pat_fixture")
  await pb.getByRole("heading", { name: "GitHub connected" }).waitFor()
  await pb.context().close()
} catch (error) {
  fail("GitHub token", error.message.split("\n")[0])
}
// "From recipes" has one column more than "Machines": every machine's name still shows whole.
try {
  const page = await open("/?tab=recipes", "personal")
  for (const width of [1024, 1280, 1440]) {
    await page.setViewportSize({ width, height: 1000 })
    const names = page.locator("#machines-table tbody td:first-child a").filter({ visible: true })
    await names.first().waitFor()
    const cut = await names.evaluateAll((links) =>
      links
        .map((link) => link.firstElementChild ?? link)
        .filter((name) => name.clientWidth < 1 || name.scrollWidth > name.clientWidth + 1)
        .map((name) => name.textContent),
    )
    if (cut.length) fail(`recipe machine names at ${width}`, cut.join(", "))
  }
  await page.context().close()
} catch (error) {
  fail("recipe machine names", `did not open: ${error.message.split("\n")[0]}`)
}
await reports("selfhost")
const reached = new Set()
const hosted = await reports("", (url) => reached.add(new URL(url).hostname))
for (const host of ours)
  if (!reached.has(host))
    fail("hosted control", `nothing reached ${host}: the console was not started with the keys above`)
if (!hosted.includes("Share usage statistics")) fail("hosted control", "no usage statistics switch")
await browser.close()
console.log(failed === 0 ? "PASS  no page speaks of plans" : `${failed} failures`)
process.exit(failed === 0 ? 0 : 1)
