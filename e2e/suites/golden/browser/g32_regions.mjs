// G-32: both regions on a machine's page (the Network page lists only your own regions). args {relays, edges (region names as pb lists
// them), machineId, relaysDown}.
import { drive, see, until } from "./lib.mjs"
import { main, open } from "./pages.mjs"

// the daemon reports its measured delays every few minutes; the machine page names a relay region only from then on
const REPORT_WAIT = 480000

await drive(async (h) => {
  const { relays, edges, machineId } = h.args
  const page = await h.page({ viewport: { width: 1280, height: 1600 } })
  // sabotage: the machine's measured times, which list its relay regions, are down
  if (h.args.relaysDown) await h.main.route(/\/api\/v1\/machines\/[^/]+\/network-latency(\?|$)/, (route) => route.fulfill({ status: 503, contentType: "application/json", body: '{"error":{"code":"unavailable","message":"unavailable"}}' }))

  h.step("the machine page: both regions under Edge regions, each reachable, and under Relay regions")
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
      // a tile says a word only when its region is not ready
      if (missing.length === 0 && !/Not reachable|Being replaced/.test(text)) return true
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
