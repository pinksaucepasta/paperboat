// G-10 second part: a freshly opened tab on the same session reattaches with history; closing ends it and the
// address then reads closed. args {path, last, windows, tag}.
import { check, drive, fail, see, textOf, until, where } from "./lib.mjs"
import { settled } from "./pages.mjs"
import { attached, live, phaseOf, sees, shellWords } from "./terminal.mjs"

await drive(async (h) => {
  const { path, last, windows, tag } = h.args
  const engine = h.engine
  const page = await h.page()

  h.step(`${engine}: the session reattaches with history in a new tab`)
  await page.goto(h.origin + path, { waitUntil: "domcontentloaded" })
  await attached(page, `${engine} reopened`)
  await sees(page, last, `${engine} history in the reopened tab`, 45000)
  await live(page, shellWords(windows), `${tag}e`, `${engine} the reopened session is live`)

  h.step(`${engine}: close the terminal`)
  await page.getByRole("button", { name: "Close terminal" }).first().click()
  const dialog = page.getByRole("alertdialog")
  await see(page, dialog, `${engine}: the close confirmation`)
  await dialog.getByRole("button", { name: "Close terminal" }).click()
  await until(() => new URL(page.url()).pathname === "/terminals", 60000, `${engine}: closing returns to /terminals`)
  // let the app finish arriving: its address changes before the list is there, and a navigation still in flight
  // would cut off the next one
  await settled(page, `${engine}: the Terminals list after closing`)
  await page.goto(h.origin + path, { waitUntil: "domcontentloaded" })
  let phase = null
  await until(async () => (phase = await phaseOf(page)) === "closed", 60000, `${engine}: the closed session reads closed`).catch(async (error) => fail(`${error.message}; phase ${phase} at ${where(page)}: ${await textOf(page)}`))
  check(phase === "closed", `${engine}: the closed session reads ${phase}`)

  h.noServerErrors(`${engine} reattach and close`)
  return { ok: true }
})
