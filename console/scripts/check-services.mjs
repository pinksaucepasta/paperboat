// Browser check against the real server for Network > Services, the machine's Services tab and its Front desk:
// publish a port and a host (the row shows the full address it opens), see a taken name refused inline, rename and
// unpublish through the row menu, switch the exit node, scan, and change the front desk and see it persist.
// Needs an account with one machine it manages (the check removes its services and restores the machine at the end).
//   STATE=<storage state of that account> CHROME=<Chromium> CONSOLE_ORIGIN=<console origin> node check-services.mjs
import { chromium } from "playwright-core"

const { STATE, CHROME, CONSOLE_ORIGIN: origin } = process.env
for (const [name, value] of Object.entries({ STATE, CHROME, CONSOLE_ORIGIN: origin }))
  if (!value) throw new Error(`${name} is not set; see the header of check-services.mjs`)

let failed = 0
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${step}${detail ? `  (${detail})` : ""}`)
}
const browser = await chromium.launch({ executablePath: CHROME })
const page = await (await browser.newContext({ storageState: STATE, viewport: { width: 1440, height: 900 } })).newPage()
const call = (method, path, body) =>
  page.evaluate(
    async ([method, path, body]) => {
      const res = await fetch(`/api/v1/${path}`, { method, headers: { "content-type": "application/json" }, body })
      return { status: res.status, data: (await res.json().catch(() => ({}))).data }
    },
    [method, path, body && JSON.stringify(body)],
  )
const names = ["c8svcport", "c8svchost", "c8svcrenamed"]
const row = (text) => page.locator("tbody tr", { hasText: text })

await page.goto(`${origin}/network`, { waitUntil: "networkidle" })
const machine = (await call("GET", "machines?limit=1")).data.items[0]
if (!machine?.can_manage) throw new Error("the account needs one machine it manages")
const originalDesk = (await call("GET", `machines/${machine.id}/front-desk`)).data
const originalExit = (await call("GET", `machines/${machine.id}`)).data.exit_node_offered === true
const cleanup = async () => {
  for (const item of (await call("GET", "services")).data?.items ?? [])
    if (names.includes(item.name)) await call("DELETE", `services/${item.id}`)
  await call("PUT", `machines/${machine.id}/exit-node`, { offered: originalExit })
  await call("PUT", `machines/${machine.id}/front-desk`, originalDesk)
}
try {
  await cleanup()
  await page.reload({ waitUntil: "networkidle" })
  await page.locator("section#services").waitFor()

  const publish = async (kind, name, fill) => {
    await page.getByRole("button", { name: "Publish a service" }).first().click()
    const dialog = page.getByRole("dialog")
    await dialog.getByRole("button", { name: kind, exact: true }).click()
    await dialog.getByText("Machine", { exact: true }).locator("xpath=following::button[1]").click()
    await page.getByRole("option").first().click()
    await dialog.getByLabel("Name", { exact: true }).fill(name)
    await fill(dialog)
    return dialog
  }

  // A port on the machine: the review line shows the address it opens.
  let dialog = await publish("This machine’s port", names[0], (d) => d.getByLabel("Port", { exact: true }).fill("8124"))
  log((await dialog.getByText(new RegExp(`^${names[0]}\\.[^.<]+\\.[^.<]+`)).count()) > 0, "the review shows <name>.<machine>.<domain>")
  await dialog.getByRole("button", { name: "Save" }).click()
  await dialog.waitFor({ state: "hidden", timeout: 15000 }).catch(() => {})
  log(await row(`${names[0]}.${machine.alias}.`).getByText("8124", { exact: true }).isVisible(), "a port service shows its address and port")

  // The same name again is refused under the Name field and the dialog stays open.
  dialog = await publish("This machine’s port", names[0], (d) => d.getByLabel("Port", { exact: true }).fill("8125"))
  await dialog.getByRole("button", { name: "Save" }).click()
  await dialog.locator("[data-slot=field-error]").waitFor({ timeout: 15000 }).catch(() => {})
  log((await dialog.locator("[data-slot=field-error]").count()) > 0 && (await dialog.isVisible()), "a taken name is refused inline")
  await dialog.getByRole("button", { name: "Cancel" }).click()

  // A host on the machine's network: a client address and a port list (the machine checks common ports itself);
  // a bad range is refused before saving.
  dialog = await publish("A host on its network", names[1], (d) => d.getByLabel("Host", { exact: true }).fill("192.168.1.20"))
  await dialog.getByRole("button", { name: "Save" }).click()
  await dialog.waitFor({ state: "hidden", timeout: 15000 }).catch(() => {})
  const listed = (await call("GET", "services")).data.items
  const host = listed.find((i) => i.name === names[1])
  log(host?.kind === "host" && /^127\.100\.(1[2-9]\d|2\d\d)\./.test(host.address ?? ""), "a host service gets a 127.100.128.x address", host?.address)
  const hostRow = row(`${names[1]}.`)
  await hostRow.getByText(/^(Checking ports…|No ports yet\. Add the port this service uses\.|\d)/).first().waitFor({ timeout: 15000 }).catch(() => {})
  log(await hostRow.getByRole("button", { name: "Add port" }).isVisible(), "a host service offers Add port")
  await page.getByRole("button", { name: new RegExp(`^Actions for ${names[1]}\\.`) }).click()
  await page.getByRole("menuitem", { name: "Open on port…" }).click()
  await page.getByRole("dialog").getByLabel("Port", { exact: true }).fill("5498")
  log(await page.getByRole("dialog").getByText(new RegExp(`^5498\\.${names[1]}\\.`)).isVisible(), "Open on port shows the address it opens")
  await page.getByRole("dialog").getByRole("button", { name: "Cancel" }).click()
  await call("PATCH", `services/${host.id}`, { add_ports: [5498] })
  await page.reload({ waitUntil: "networkidle" })
  log(await row(`${names[1]}.`).getByText("5498", { exact: true }).isVisible(), "an added port shows as a chip")
  await row(`${names[1]}.`).getByRole("button", { name: "Remove port 5498" }).click()
  await row(`${names[1]}.`).getByRole("button", { name: "Remove port 5498" }).waitFor({ state: "detached", timeout: 15000 }).catch(() => {})
  log(!((await call("GET", "services")).data.items.find((i) => i.id === host.id)?.ports ?? "").split(",").includes("5498"), "Remove port removes only that port")
  dialog = await publish("A whole network range", names[2], (d) => d.getByLabel("Range", { exact: true }).fill("192.168.1.0"))
  log(await dialog.getByRole("button", { name: "Save" }).isDisabled(), "a range without a length cannot be saved")
  await dialog.getByRole("button", { name: "Cancel" }).click()

  // Rename and unpublish through the row menu.
  await page.getByRole("button", { name: new RegExp(`^Actions for ${names[0]}\\.`) }).click()
  await page.getByRole("menuitem", { name: "Rename" }).click()
  await page.getByRole("dialog").getByLabel("Name", { exact: true }).fill(names[2])
  await page.getByRole("dialog").getByRole("button", { name: "Rename" }).click()
  await row(`${names[2]}.`).waitFor({ timeout: 15000 }).catch(() => {})
  log((await row(`${names[2]}.`).count()) === 1 && (await row(`${names[0]}.`).count()) === 0, "Rename changes the name in place")
  await page.getByRole("button", { name: new RegExp(`^Actions for ${names[2]}\\.`) }).click()
  await page.getByRole("menuitem", { name: "Unpublish" }).click()
  await page.getByRole("alertdialog").getByRole("button", { name: "Unpublish" }).click()
  await row(`${names[2]}.`).waitFor({ state: "detached", timeout: 15000 }).catch(() => {})
  const after = (await call("GET", "services")).data.items
  log(!after.some((i) => i.name === names[2]) && after.some((i) => i.name === names[1]), "Unpublish removes only that service")

  // The machine's own tab: its services, a scan, the exit node.
  await page.goto(`${origin}/machines/${machine.id}/services`, { waitUntil: "networkidle" })
  log(await row(`${names[1]}.`).isVisible(), "the machine's Services tab lists its services")
  await page.getByRole("button", { name: "Discovered" }).click()
  log(await page.getByRole("button", { name: /^(Scan|Scanning…)$/ }).first().isVisible(), "the Discovered view offers Scan")
  const exit = page.getByRole("switch", { name: "Offer this machine as an exit node" })
  await exit.click()
  await page.waitForResponse((r) => r.url().includes("/exit-node") && r.request().method() === "PUT").catch(() => {})
  log((await call("GET", `machines/${machine.id}`)).data.exit_node_offered === !originalExit, "the exit node switch is saved")
  log(await page.getByText("Not a kill switch.").isVisible(), "the exit node says what it does not do")

  // Front desk on the machine page.
  await page.goto(`${origin}/machines/${machine.id}`, { waitUntil: "networkidle" })
  const desk = page.getByLabel("Front desk port")
  await desk.waitFor({ timeout: 20000 })
  log((await desk.inputValue()) === String(originalDesk.port), "front desk shows the saved port", await desk.inputValue())
  await page.getByRole("button", { name: originalDesk.scheme, exact: true }).click()
  await page.getByRole("menuitemradio", { name: originalDesk.scheme === "http" ? "https" : "http" }).click()
  await desk.fill("8443")
  await page.getByRole("button", { name: "Save", exact: true }).click()
  await page.getByText(/^Front desk set to /).waitFor({ timeout: 15000 }).catch(() => {})
  const saved = (await call("GET", `machines/${machine.id}/front-desk`)).data
  log(saved.port === 8443 && saved.scheme !== originalDesk.scheme, "Save stores scheme and port", JSON.stringify(saved))
  await page.reload({ waitUntil: "networkidle" })
  log((await page.getByLabel("Front desk port").inputValue()) === "8443", "front desk persists after reload")
  await desk.fill("70000")
  log(
    (await page.getByLabel("Front desk port").getAttribute("aria-invalid")) === "true" &&
      (await page.getByRole("button", { name: "Save", exact: true }).isDisabled()),
    "an invalid port cannot be saved",
  )

  // Without machine management the front desk and the exit node are read-only.
  const readonly = await (await browser.newContext({ storageState: STATE, viewport: { width: 1440, height: 900 } })).newPage()
  await readonly.context().route("**/api/v1/machines**", async (route) => {
    const response = await route.fetch()
    const body = await response.json()
    if (body.data?.items) body.data.items = body.data.items.map((m) => ({ ...m, can_manage: false }))
    else if (body.data?.id) body.data.can_manage = false
    return route.fulfill({ contentType: "application/json", body: JSON.stringify(body) })
  })
  await readonly.goto(`${origin}/machines/${machine.id}`, { waitUntil: "networkidle" })
  await readonly.getByText("Addresses that match no name go here.").waitFor({ timeout: 20000 })
  const readonlyDesk = readonly.locator("section", { hasText: "Front desk" }).last()
  await readonlyDesk.getByText(/ on \d+$/).waitFor({ timeout: 20000 }).catch(() => {})
  log((await readonly.getByLabel("Front desk port").count()) === 0, "without machine management the front desk is read-only")
  await readonly.goto(`${origin}/machines/${machine.id}/services`, { waitUntil: "networkidle" })
  log(
    await readonly.getByRole("switch", { name: "Offer this machine as an exit node" }).isDisabled(),
    "without machine management the exit node switch is disabled",
  )
} finally {
  await cleanup()
  await browser.close()
}
process.exit(failed ? 1 : 0)
