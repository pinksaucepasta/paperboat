// G-30: /activity of a new account. args {phase: "first"|"events", machineName}.
// A new account is never without activity: its first sign-in is itself an event (written with the account), so
// "first" asserts what such an account shows: either the empty state or exactly its own sign-in, nothing else.
import { check, drive, equal, fail, see, textOf, until, where } from "./lib.mjs"
import { main, open, settled, sound } from "./pages.mjs"
import { judgePolling } from "./polling.mjs"

const rows = (page) =>
  main(page).locator("li").evaluateAll((items) =>
    items
      .filter((item) => item.querySelector("time[datetime]"))
      .map((item) => ({ at: item.querySelector("time[datetime]").getAttribute("datetime"), text: item.innerText.replace(/\s+/g, " ").trim() })),
  )

async function events(h, page) {
  const reply = await page.request.get(`${h.origin}/api/v1/activity?workspace=personal&limit=50`, { failOnStatusCode: false })
  check(reply.ok(), `GET /api/v1/activity answered ${reply.status()}`)
  const data = (await reply.json()).data
  return Array.isArray(data) ? data : (data?.items ?? data?.events ?? [])
}

await drive(async (h) => {
  const page = await h.page({ viewport: { width: 1280, height: 1600 } })
  const requests = []
  page.on("request", (request) => {
    const url = new URL(request.url())
    if (url.origin === h.origin && url.pathname.startsWith("/api/v1/")) requests.push({ at: Date.now(), path: url.pathname })
  })
  await open(h, page, "/activity", { what: "/activity" })

  if (h.args.phase === "first") {
    h.step("a new account's activity")
    await until(async () => (await rows(page)).length > 0 || (await main(page).getByText("No activity yet").count()) > 0, 45000, "/activity shows the empty state or the first event")
    const shown = await rows(page)
    if (shown.length === 0) {
      await see(page, main(page).getByText("Machines added, terminals opened, tunnels created and other changes show up here."), "the empty state's explanation")
      return { empty: true, rows: 0 }
    }
    check(shown.every((row) => /signed in/.test(row.text)), `a brand-new account shows other events than its sign-in: ${shown.map((row) => row.text).join(" | ").slice(0, 300)}`)
    return { empty: false, rows: shown.length }
  }

  h.step("the sign-in and the added machine, newest first")
  const added = new RegExp(`added the machine.*${h.args.machineName}`, "i")
  let shown = []
  await until(async () => {
    shown = await rows(page)
    if (shown.some((row) => added.test(row.text)) && shown.some((row) => /signed in/.test(row.text))) return true
    await page.reload({ waitUntil: "domcontentloaded" })
    await settled(page, "/activity reloaded")
    return false
  }, 90000, "the sign-in and the machine addition are both listed", 5000).catch((error) => fail(`${error.message}; rows: ${shown.map((row) => row.text).join(" | ").slice(0, 400)}`))
  const times = shown.map((row) => Date.parse(row.at))
  check(times.every((time) => !Number.isNaN(time)), "a row has no readable time")
  for (let i = 1; i < times.length; i++) check(times[i - 1] >= times[i] - 1000, `rows are not newest first: row ${i} is newer than the row above it (${shown[i - 1].at} before ${shown[i].at})`)
  const machineRow = shown.findIndex((row) => added.test(row.text))
  const signInRow = shown.length - 1 - [...shown].reverse().findIndex((row) => /signed in/.test(row.text))
  check(machineRow < signInRow, `the machine addition (row ${machineRow}) is not above the first sign-in (row ${signInRow})`)
  const stored = await events(h, page)
  equal(shown.length, Math.min(stored.length, shown.length), "the page shows no more rows than there are events")
  check(shown.length >= Math.min(stored.length, 50) - 1, `the page shows ${shown.length} of ${stored.length} events`)
  sound(await main(page).innerText(), "/activity with events")

  h.step("no per-row polling")
  await open(h, page, "/activity", { what: "/activity before watching its requests" })
  await page.waitForTimeout(3000)
  const since = Date.now()
  await page.waitForTimeout(65000) // longer than the page's one-minute tick that reformats the times
  const seconds = (Date.now() - since) / 1000
  const during = requests.filter((request) => request.at >= since)
  const counted = new Map()
  for (const request of during) counted.set(request.path, (counted.get(request.path) ?? 0) + 1)
  const list = counted.get("/api/v1/activity") ?? 0
  const perRow = [...counted.keys()].filter((path) => path.startsWith("/api/v1/activity/"))
  const summary = [...counted].map(([path, count]) => `${path} x${count}`).join(", ") || "none"
  check(perRow.length === 0, `the idle activity page requests per row: ${perRow.slice(0, 5).join(", ")}`)
  check(list <= 2, `the idle activity page fetched the list ${list} times in 65s: ${summary}`)
  // rows must not each cause requests of their own (a path with a row's id, or one path fetched about once per row), and
  // a poll shared by all rows (the console's presence poll of /api/v1/machines, every ~3 s) stays at its rate
  const problems = judgePolling([...counted], shown.length, seconds)
  check(problems.length === 0, problems.join("; "))
  await see(page, main(page).locator("li time[datetime]"), `the rows are still there at ${where(page)}: ${await textOf(page, 100)}`)
  h.noServerErrors("/activity")
  return { rows: shown.length, idle_requests: summary }
})
