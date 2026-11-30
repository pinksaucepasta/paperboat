// G-09: the console's machine list and overview. args {id, name, version, os, online, timeout_ms}.
import { check, drive, see, textOf, until } from "./lib.mjs"

await drive(async (h) => {
  const page = await h.page()
  const { id, name, version, os, online, timeout_ms: timeout = 45000 } = h.args
  h.step("open the machine list (the console's home page)")
  await page.goto(`${h.origin}/`)
  const row = page.locator("section#machines-table tr").filter({ has: page.locator(`a[href="/machines/${id}"]`) })
  await see(page, row, `the row of ${name} on the machine list`, 60000)
  const rowText = async () => (await row.first().innerText()).replace(/\s+/g, " ")
  h.step(online ? "the row shows it Online with OS and version" : "the row turns Offline")
  if (online) {
    await until(async () => !/\boffline\b/i.test(await rowText()), timeout, `${name} not shown Offline on the machine list`)
    const text = await rowText()
    check(text.includes(name), `the row does not name ${name}: ${text.slice(0, 300)}`)
    check(text.toLowerCase().includes(os.toLowerCase()), `the row does not show the OS ${os}: ${text.slice(0, 300)}`)
    check(text.includes(version), `the row does not show the pb version ${version}: ${text.slice(0, 300)}`)
  } else {
    await until(async () => /\boffline\b/i.test(await rowText()), timeout, `${name} shown Offline on the machine list`)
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
