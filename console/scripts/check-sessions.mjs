// Browser check for Account's "Where you're signed in" against scripts/network-stub.mjs (run-network-checks.mjs starts it):
// own-accounts server-grouped rows (current first, 9 sign-ins with newest IP, 10 rows per page, pager, group and single
// sign-out), cloud CliSessions using the same component, and 360px phone fit.
//   STATE=<storage state> CHROME=<Chromium> CONSOLE_ORIGIN=<console origin> [PW_MODULE=<playwright-core index.mjs>] node check-sessions.mjs
const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { STATE, CHROME, SHOTS, CONSOLE_ORIGIN: origin } = process.env
for (const [name, value] of Object.entries({ STATE, CHROME, CONSOLE_ORIGIN: origin }))
  if (!value) throw new Error(`${name} is not set; see the header of check-sessions.mjs`)

let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${!ok && detail ? `  (${detail})` : ""}`)
}
const browser = await chromium.launch({ executablePath: CHROME })
const { hostname } = new URL(origin)
const open = async (viewport, cookies = [], colorScheme = "light") => {
  const context = await browser.newContext({ storageState: STATE, viewport, colorScheme })
  if (cookies.length) await context.addCookies(cookies)
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  return page
}
const seen = (locator) =>
  locator
    .first()
    .waitFor()
    .then(
      () => true,
      () => false,
    )
const sectionOf = (page) =>
  page.locator("section", { has: page.getByRole("heading", { name: "Where you’re signed in" }) })

try {
  // Own-accounts mode: server-grouped rows, current first, newest IP on the grouped row, 10 per page.
  const ownCookie = [{ name: "pb-stub-sessions", value: "own", domain: hostname, path: "/" }]
  const own = await open({ width: 1440, height: 900 }, ownCookie)
  const deletes = []
  own.on("request", (req) => {
    if (req.method() === "DELETE" && req.url().includes("/api/v1/auth/sessions/"))
      deletes.push(req.url().split("/api/v1/")[1])
  })
  await own.goto(`${origin}/account`, { waitUntil: "networkidle", timeout: 60000 })
  const list = sectionOf(own)
  const rows = list.locator("div.border-b.border-divider")
  log(await seen(list.getByText("Chrome on Linux (this one)")), "own-accounts shows the current browser row")
  const firstText = await rows.nth(0).innerText()
  const secondText = await rows.nth(1).innerText()
  log(
    firstText.includes("Chrome on Linux (this one)") && firstText.includes("203.0.113.1"),
    "the current browser is first with its IP",
    firstText,
  )
  log(
    secondText.includes("Chrome on Linux") && secondText.includes("198.51.100.9") && secondText.includes("9 sign-ins"),
    "grouped sign-ins show one row with newest IP and count",
    secondText,
  )
  log(
    (await rows.count()) === 10 && (await seen(list.getByText("1–10 of 12"))),
    "page 1 shows at most 10 rows with pager",
    `rows=${await rows.count()}`,
  )
  await list.getByRole("button", { name: "Next", exact: true }).click()
  log(
    (await seen(list.getByText("11–12 of 12"))) &&
      (await rows.count()) === 2 &&
      (await seen(list.getByText("Firefox 9 on macOS"))) &&
      (await seen(list.getByText("Firefox 10 on macOS"))),
    "page 2 shows the remaining 2 rows with no overlap",
  )
  await list.getByRole("button", { name: "Previous", exact: true }).click()
  await seen(list.getByText("1–10 of 12"))

  // Check 360px readability and capture 1280/360 light/dark shots before deleting the 9 sign-ins row.
  const ownPhone = await open({ width: 360, height: 740 }, ownCookie)
  await ownPhone.goto(`${origin}/account`, { waitUntil: "networkidle", timeout: 60000 })
  await seen(sectionOf(ownPhone).getByText("Chrome on Linux (this one)"))
  const ownOverflow = await ownPhone.evaluate(() => document.documentElement.scrollWidth - innerWidth)
  log(ownOverflow <= 0, "own-accounts sessions fit 360px", `${ownOverflow}px wider`)
  const detailLine = sectionOf(ownPhone)
    .locator("div.border-b.border-divider")
    .nth(1)
    .locator("span.text-muted-foreground")
  const detailCheck = await detailLine.evaluate((el) => ({
    text: el.textContent ?? "",
    clipped: el.scrollWidth > el.clientWidth + 1,
  }))
  log(
    !detailCheck.clipped && detailCheck.text.includes("9 sign-ins") && detailCheck.text.includes("used "),
    "at 360px, 9 sign-ins and the relative time are readable without clipping",
    JSON.stringify(detailCheck),
  )

  if (SHOTS) {
    for (const [label, viewport] of [
      ["1280", { width: 1280, height: 800 }],
      ["360", { width: 360, height: 740 }],
    ]) {
      for (const scheme of ["light", "dark"]) {
        const sp = await open(viewport, ownCookie, scheme)
        await sp.goto(`${origin}/account`, { waitUntil: "networkidle", timeout: 60000 })
        const sec = sectionOf(sp)
        await sec.getByText("Chrome on Linux (this one)").waitFor()
        await sec.scrollIntoViewIfNeeded()
        await sp.screenshot({ path: `${SHOTS}/sign-ins-${label}-${scheme}.png`, animations: "disabled" })
        await sp.context().close()
      }
    }
  }

  // Group sign-out calls DELETE with ?group=1 and preserves the current browser.
  await rows.nth(1).getByRole("button", { name: "Sign out", exact: true }).click()
  const confirm = own.getByRole("alertdialog")
  log(
    await seen(confirm.getByText("Sign out 9 Chrome on Linux sign-ins?")),
    "group sign-out confirmation names the count and client",
  )
  await confirm.getByRole("button", { name: "Sign out", exact: true }).click()
  await seen(list.getByText("1–10 of 11"))
  log(
    deletes[0] === "auth/sessions/s_chrome_9?group=1" &&
      (await seen(list.getByText("Chrome on Linux (this one)"))) &&
      (await list.getByText("9 sign-ins").count()) === 0,
    "group sign-out sends ?group=1 and keeps the current browser",
    deletes.join(", "),
  )

  // Single sign-out omits ?group=1.
  await rows.nth(1).getByRole("button", { name: "Sign out", exact: true }).click()
  await confirm.getByRole("button", { name: "Sign out", exact: true }).click()
  await list.getByText("Firefox 1 on macOS").waitFor({ state: "detached" })
  log(deletes[1] === "auth/sessions/s_ff_1", "single sign-out calls DELETE without ?group=1", deletes.join(", "))

  // Cloud mode: CliSessions uses the same component and groups identical rows.
  const cloud = await open({ width: 1440, height: 900 })
  const cliDeletes = []
  cloud.on("request", (req) => {
    if (req.method() === "DELETE" && req.url().includes("/api/v1/auth/cli-client-sessions/"))
      cliDeletes.push(req.url().split("/api/v1/")[1])
  })
  await cloud.goto(`${origin}/account`, { waitUntil: "networkidle", timeout: 60000 })
  const cloudList = sectionOf(cloud)
  const cloudRows = cloudList.locator("div.border-b.border-divider")
  log(
    (await seen(cloudList.getByText("This browser"))) &&
      (await seen(cloudList.getByText("Pixel 9"))) &&
      (await seen(cloudList.getByText("3 sign-ins"))),
    "cloud CliSessions groups identical sign-ins using the shared list",
  )
  await cloudRows.nth(1).getByRole("button", { name: "Sign out", exact: true }).click()
  const cloudConfirm = cloud.getByRole("alertdialog")
  log(
    await seen(cloudConfirm.getByText("Sign out 3 Pixel 9 sign-ins?")),
    "cloud group sign-out names the count and label",
  )
  await cloudConfirm.getByRole("button", { name: "Sign out", exact: true }).click()
  await cloudList.getByText("Pixel 9").waitFor({ state: "detached" })
  log(
    cliDeletes.sort().join(",") ===
      "auth/cli-client-sessions/cli_px_1,auth/cli-client-sessions/cli_px_2,auth/cli-client-sessions/cli_px_3",
    "cloud group sign-out ends all 3 sessions",
    cliDeletes.join(", "),
  )

  const cloudPhone = await open({ width: 360, height: 740 })
  await cloudPhone.goto(`${origin}/account`, { waitUntil: "networkidle", timeout: 60000 })
  await seen(sectionOf(cloudPhone).getByText("This browser"))
  const cloudOverflow = await cloudPhone.evaluate(() => document.documentElement.scrollWidth - innerWidth)
  log(cloudOverflow <= 0, "cloud sessions fit 360px", `${cloudOverflow}px wider`)
} catch (error) {
  log(false, "the check ran to its end", String(error).slice(0, 600))
} finally {
  await browser.close()
}
process.exit(failed ? 1 : 0)
