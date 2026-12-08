// G-32: both regions on the Network page and on a machine's page. args {relays, edges (region names as pb lists
// them), machineId, relaysDown}.
import { drive, see, until } from "./lib.mjs"
import { main, open } from "./pages.mjs"

// the daemon reports its measured delays every few minutes; the machine page names a relay region only from then on
const REPORT_WAIT = 480000

await drive(async (h) => {
  const { relays, edges, machineId } = h.args
  const page = await h.page({ viewport: { width: 1280, height: 1600 } })
  // sabotage: the console's relay list is down
  if (h.args.relaysDown) await h.main.route(/\/api\/v1\/relays(\?|$)/, (route) => route.fulfill({ status: 503, contentType: "application/json", body: '{"error":{"code":"unavailable","message":"unavailable"}}' }))

  h.step("/network: both regions in Relays, and the workspace's two edge regions, each Ready")
  await open(h, page, "/network")
  const section = (heading) => main(page).locator("section").filter({ has: page.getByRole("heading", { name: heading, exact: true }) }).last()
  for (const name of relays) {
    const row = section("Relays").locator("tbody tr").filter({ has: page.getByRole("cell", { name, exact: true }) })
    await see(page, row, `/network Relays: the ${name} region`, 45000)
    await until(async () => (await row.first().innerText()).includes("Ready"), 60000, `/network Relays: ${name} is Ready`)
  }
  // Edges lists only the workspace's pair (primary and backup): any two of the serving regions, not the machines' two
  const pair = section("Edges").locator("tbody tr")
  await see(page, pair, "/network Edges: the workspace's pair", 45000)
  await until(async () => {
    const rows = await pair.allInnerTexts()
    if (rows.length === 2 && rows.every((row) => row.includes("Ready"))) return true
    throw new Error(`Edges shows: ${rows.join(" | ").replace(/\s+/g, " ").slice(0, 200)}`)
  }, 60000, "/network Edges: two regions, each Ready")
  await h.shot(page, "network-regions")

  h.step("the machine page: both regions under Edge regions and Relay regions")
  const path = `/machines/${machineId}`
  await open(h, page, path, { what: "/machines/<machine>" })
  const block = (title) => main(page).getByRole("heading", { name: title, exact: true }).locator("..")
  const started = Date.now()
  for (const [title, names, wait] of [["Edge regions", edges, 60000], ["Relay regions", relays, REPORT_WAIT]]) {
    await see(page, block(title), `the machine page: ${title}`, 45000)
    let loaded = Date.now()
    await until(async () => {
      const text = await block(title).innerText()
      const missing = names.filter((name) => !text.includes(name))
      if (missing.length === 0) return true
      if (Date.now() - loaded > 45000) {
        await page.reload({ waitUntil: "domcontentloaded" })
        loaded = Date.now()
      }
      throw new Error(`${title} does not show ${missing.join(", ")}; it shows: ${text.replace(/\s+/g, " ").slice(0, 200)}`)
    }, wait, `the machine page shows both regions under ${title}`, 3000)
  }
  await h.shot(page, "machine-regions")

  h.noServerErrors("the region pages")
  return { relay_regions: relays, edge_regions: edges, machine_page_seconds: Math.round((Date.now() - started) / 1000) }
})
