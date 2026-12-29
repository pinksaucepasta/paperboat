// G-31 key rotation: the smoke's console start. Opens the CLI terminal session the smoke attached to and clicks Start
// recording as the account (a recording starts only in the web terminal; the team's first one makes the recording key).
// args {session, vaultPassword}.
import { check, drive, fail, see, textOf, until, where } from "./lib.mjs"
import { attached } from "./terminal.mjs"

await drive(async (h) => {
  const { session, vaultPassword } = h.args
  check(/^[A-Za-z0-9_.-]+$/.test(session ?? ""), "the session id is letters, digits, _ . -")
  const page = await h.page()

  h.step("open the attached session's terminal page")
  await page.goto(`${h.origin}/terminals/${encodeURIComponent(session)}`, { waitUntil: "domcontentloaded" })
  await attached(page, "the session the smoke attached to")

  h.step("start the recording")
  const record = page.getByRole("button", { name: "Start recording", exact: true })
  await see(page, record, "the Start recording button", 60000)
  await record.click()
  const vault = page.getByLabel("Environment password")
  if (await vault.isVisible().catch(() => false)) {
    await vault.fill(vaultPassword)
    await page.getByRole("button", { name: "Unlock" }).click()
  }
  const toast = page.locator("[data-sonner-toast]").first()
  await until(async () => (await page.locator("[data-terminal-recording]").count()) > 0 || (await toast.isVisible().catch(() => false)),
    60000, "the recording indicator or a refusal shows")
  if (!(await page.locator("[data-terminal-recording]").count())) fail(`the console refused the recording: ${(await toast.innerText()).replace(/\s+/g, " ").slice(0, 200)} at ${where(page)}`)
  await page.getByRole("button", { name: "Stop recording", exact: true }).waitFor({ timeout: 15000 }).catch(async () => fail(`the recording indicator shows but the control stays: ${await textOf(page, 200)}`))

  h.noServerErrors("starting the recording")
  return { started: true }
})
