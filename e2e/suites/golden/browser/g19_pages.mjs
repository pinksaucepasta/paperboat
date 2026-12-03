// G-19: every first-session page of an account with one online machine renders with its data. Every page is
// checked even after one fails; the failure lists them all. args {machineId, machineName, email}.
// Then the sweep: every console route (sweep.mjs ROUTES) is opened on its own page, must settle with no uncaught page
// error, no error boundary text and no 5xx, and is left idle for 30 s; the /api/ requests it made are judged against the
// console's documented polls (sweep.mjs POLLS). Loads, crashes and loops only: no page action is taken.
import { check, drive, fail, see, until } from "./lib.mjs"
import { main, open } from "./pages.mjs"
import { IDLE_SECONDS, REAUTH, ROUTES, judgeIdle } from "./sweep.mjs"

const PARALLEL = 4 // pages swept at once: the sweep is 26 routes x (load + 30 s idle)

await drive(async (h) => {
  const { machineId, machineName, email } = h.args
  const page = await h.page()
  const names = (target) => target.getByText(machineName, { exact: false })
  // the machine page's header and tab bar prove the machine loaded; each tab must then render its own settled content
  const machine = (slug) => ({
    path: `/machines/${machineId}${slug ? "/" + slug : ""}`,
    data: async () => {
      await see(page, page.getByText(machineName, { exact: false }), `the machine's name on ${slug || "overview"}`)
      await see(page, page.locator(`a[href$="/machines/${machineId}${slug ? "/" + slug : ""}"]`), `the ${slug || "overview"} tab link`)
    },
  })
  const pages = [
    { path: "/", data: () => see(page, names(main(page)), "home lists the machine") },
    ...["", "terminals", "previews", "tunnels", "files", "environment", "config", "usage", "activity"].map(machine),
    { path: "/previews", expect: ["Previews"] },
    { path: "/tunnels", expect: ["Tunnels"] },
    { path: "/files", expect: ["Files"] },
    { path: "/terminals", expect: ["Terminal"] },
    { path: "/account", data: () => until(async () => {
      const text = (await page.locator("body").innerText()) + (await page.locator("input").evaluateAll((inputs) => inputs.map((input) => input.value).join(" ")))
      return text.toLowerCase().includes(email.toLowerCase())
    }, 30000, "/account shows the signed-in address") },
    { path: "/settings/api-tokens", data: () => see(page, main(page).getByRole("link", { name: "Create token" }), "the Create token action") },
  ]

  const problems = []
  const rendered = []
  for (const entry of pages) {
    h.step(entry.path.replace(machineId, "<machine>"))
    const serverBefore = h.serverErrors.length
    const thrownBefore = h.pageErrors.length
    try {
      await open(h, page, entry.path, { what: entry.path.replace(machineId, "<machine>"), expect: entry.expect ?? [] })
      if (entry.data) await entry.data()
      await page.waitForTimeout(1500) // late requests of this page, so a 5xx is charged to it
      check(h.serverErrors.length === serverBefore, `server errors: ${h.serverErrors.slice(serverBefore).map((e) => `${e.status} ${e.url} ${e.reference}`).join("; ")}`)
      check(h.pageErrors.length === thrownBefore, `uncaught page errors: ${h.pageErrors.slice(thrownBefore).map((e) => e.error).join("; ")}`)
      rendered.push(entry.path)
    } catch (error) {
      problems.push(`${entry.path.replace(machineId, "<machine>")}: ${error.message.slice(0, 260)}`)
      await h.shot(page, `failed-${problems.length}`)
    }
  }
  if (problems.length) fail(`${problems.length}/${pages.length} pages failed: ${problems.join(" || ")}`)

  h.step("sweep: every console page loads, throws nothing and does not loop")
  const sweepProblems = []
  const sweep = async (route) => {
    const path = route.replace("<machine>", machineId)
    const swept = await h.context({ state: h.input.state, label: "sweep" }).then((context) => context.newPage())
    const counted = new Map()
    const thrown = []
    const broken = []
    const started = Date.now()
    swept.on("request", (request) => {
      const url = new URL(request.url())
      if (url.origin === h.origin && url.pathname.startsWith("/api/")) counted.set(url.pathname, (counted.get(url.pathname) ?? 0) + 1)
    })
    swept.on("pageerror", (error) => thrown.push(error.message.slice(0, 160)))
    swept.on("response", (response) => response.status() >= 500 && broken.push(`${response.status()} ${new URL(response.url()).pathname}`))
    try {
      await open(h, swept, path, { what: route, reauth: REAUTH.includes(route) })
      await swept.waitForTimeout(IDLE_SECONDS * 1000)
      const found = [...thrown.map((m) => `uncaught page error: ${m}`), ...broken.map((m) => `server error: ${m}`), ...judgeIdle([...counted], route, (Date.now() - started) / 1000)]
      if (found.length) sweepProblems.push(`${route}: ${found.join("; ")}`)
    } catch (error) {
      sweepProblems.push(`${route}: ${error.message.slice(0, 260)}`)
      await h.shot(swept, `sweep-failed-${sweepProblems.length}`)
    } finally {
      await swept.context().close().catch(() => {})
    }
  }
  for (let i = 0; i < ROUTES.length; i += PARALLEL) await Promise.all(ROUTES.slice(i, i + PARALLEL).map(sweep))
  if (sweepProblems.length) fail(`${sweepProblems.length}/${ROUTES.length} swept pages failed: ${sweepProblems.join(" || ")}`)
  return { rendered: rendered.length, swept: ROUTES.length }
})
