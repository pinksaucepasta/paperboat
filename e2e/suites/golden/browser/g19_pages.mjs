// G-19: every first-session page of an account with one online machine renders with its data. Every page is
// checked even after one fails; the failure lists them all. args {machineId, machineName, email}.
import { check, drive, fail, see, until } from "./lib.mjs"
import { main, open } from "./pages.mjs"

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
  return { rendered: rendered.length }
})
