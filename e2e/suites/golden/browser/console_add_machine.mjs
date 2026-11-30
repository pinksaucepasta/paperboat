// G-08: the console's Add machine dialog hands out the one-shot token inside its install command.
// args {shell: "posix" | "powershell"}. Returns {token}; the caller registers it as a secret, it is never logged.
import { drive, fail, see } from "./lib.mjs"

await drive(async (h) => {
  const page = await h.page()
  const shell = h.args.shell || "posix"
  h.step("open Add machine")
  await page.goto(`${h.origin}/`) // the machine list and Add machine are on the home page
  const open = page.getByRole("button", { name: "Add machine" })
  await see(page, open, "the Add machine button", 60000)
  await open.first().click()
  const dialog = page.getByRole("dialog")
  await see(page, dialog.getByText("Add a machine"), "the Add a machine dialog")
  h.step("pick the operating system")
  const choice = dialog.getByRole("group", { name: "Operating system of the new computer" })
    .getByText(shell === "powershell" ? "Windows" : "macOS and Linux")
  await see(page, choice, "the operating system choice")
  await choice.first().click()
  h.step("read the command with the one-shot token")
  const pattern = shell === "powershell" ? /\$env:PB_TOKEN\s*=\s*'([^']+)'/ : /PB_TOKEN='([^']+)'/
  const end = Date.now() + 60000
  for (;;) {
    const found = (await dialog.first().innerText()).match(pattern)
    if (found) {
      h.noServerErrors("Add machine")
      return { token: found[1] }
    }
    if (Date.now() >= end) fail("the Add machine dialog showed no command with a PB_TOKEN within 60s")
    await new Promise((resolve) => setTimeout(resolve, 500))
  }
})
