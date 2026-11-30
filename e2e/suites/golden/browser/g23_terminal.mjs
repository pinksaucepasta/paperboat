// G-23 last part: the member, in the team's workspace, opens a terminal on the team-shared machine from its page.
// args {slug, machineId, machineName, windows, tag}.
import { drive, see } from "./lib.mjs"
import { main, settled } from "./pages.mjs"
import { live, openNewTerminal, shellWords } from "./terminal.mjs"

await drive(async (h) => {
  const { slug, machineId, machineName, windows, tag } = h.args
  const page = await h.page()
  await h.main.addCookies([{ name: "pb-workspace", value: slug, url: h.origin }])

  h.step("the team shows on the member's Team page")
  await page.goto(`${h.origin}/team`, { waitUntil: "domcontentloaded" })
  await settled(page, "/team of the member")
  await see(page, main(page).getByRole("heading", { name: slug }), "the team's name on the member's Team page")

  h.step("the shared machine is listed in the team workspace")
  await page.goto(h.origin + "/", { waitUntil: "domcontentloaded" })
  await settled(page, "the team's machines")
  await see(page, main(page).getByText(machineName, { exact: false }), "the shared machine in the team's machine list", 60000)

  h.step("open a terminal on the shared machine")
  const terminal = await openNewTerminal(h, h.main, page, machineId, "team member")
  await live(terminal.page, shellWords(windows), tag, "the member's terminal on the shared machine")
  h.noServerErrors("the member's terminal")
  return { ok: true }
})
