// G-09: the console's machine list and overview. args {id, name, version, os, online, timeout_ms}.
import { writeFileSync } from "node:fs"

import { check, drive, see, textOf, until } from "./lib.mjs"
import { machineListUrl } from "./machinetabs.mjs"

await drive(async (h) => {
  const page = await h.page()
  const { id, name, version, os, online, recipe = false, timeout_ms: timeout = 45000 } = h.args
  h.step(`open the machine list (the console's home page${recipe ? ", Recipe machines tab" : ""})`)
  await page.goto(machineListUrl(h.origin, recipe))
  const row = page.locator("section#machines-table tr").filter({ has: page.locator(`a[href="/machines/${id}"]`) })
  await see(page, row, `the row of ${name} on the machine list`, 60000)
  const rowText = async () => (await row.first().innerText()).replace(/\s+/g, " ")
  // A row shows reachability only as the dot beside the name; the dot's accessible name is the status.
  const connected = row.first().locator('[aria-label="Connected"]')
  const away = row.first().locator('[aria-label="Offline"], [aria-label^="Last seen"]')
  const status = (wanted, other) => async () => {
    if ((await wanted.count()) === 1 && (await other.count()) === 0) return true
    const labels = await row.first().locator("[aria-label]").evaluateAll((all) => all.map((e) => e.getAttribute("aria-label")))
    throw new Error(`the row's labels are ${JSON.stringify(labels)}`)
  }
  if (h.args.watch_offline) {
    // An already open list page, as the user has it: says when its own row changed, in this runner's clock.
    h.step("watch the open machine list while the machine is switched off")
    await until(status(connected, away), 60000, `the status dot of ${name} says Connected before the stop`)
    writeFileSync(h.args.ready_file, "watching")
    await until(status(away, connected), Number(h.args.watch_ms), `the open machine list says ${name} is Offline`, 250)
    const offlineAt = Date.now()
    await h.shot(page, "machines-watched-offline")
    h.noServerErrors("the watched machine list")
    return { offline_at_ms: offlineAt }
  }
  h.step(online ? "the row shows it Online with OS and version" : "the row turns Offline")
  if (online) {
    await until(status(connected, away), timeout, `the status dot of ${name} says Connected on the machine list`)
    const text = await rowText()
    check(text.includes(name), `the row does not name ${name}: ${text.slice(0, 300)}`)
    check(text.toLowerCase().includes(os.toLowerCase()), `the row does not show the OS ${os}: ${text.slice(0, 300)}`)
    check(text.includes(version), `the row does not show the pb version ${version}: ${text.slice(0, 300)}`)
  } else {
    await until(status(away, connected), timeout, `the status dot of ${name} says Offline or Last seen on the machine list`)
  }
  const list = await rowText()
  await h.shot(page, online ? "machines-online" : "machines-offline")

  h.step("the machine's overview shows last seen")
  await page.goto(`${h.origin}/machines/${id}`)
  await see(page, page.getByText(/last seen/i), `"Last seen" on the overview of ${name}`, 60000)
  const overview = async () => (await page.locator("body").innerText()).replace(/\s+/g, " ")
  if (online) {
    await until(async () => /last seen:?\s*connected/i.test(await overview()), timeout, "Last seen: Connected on the overview")
    check((await overview()).includes(version), `the overview does not show the pb version ${version}: ${await textOf(page, 500)}`)
  } else {
    await until(async () => !/last seen:?\s*connected/i.test(await overview()), timeout, "the overview no longer says Connected")
    check(/last seen/i.test(await overview()), "the offline overview lost its last-seen line")
  }
  await h.shot(page, online ? "overview-online" : "overview-offline")
  h.noServerErrors("the machine pages")
  return { row: list.slice(0, 300) }
})
