// G-31: make a recording in the console, then open it from the machine's tab and by its own address: both play it
// under the same rules. args {machineId, windows, tag, vaultPassword, breakReplay}.
import { check, drive, equal, fail, firstOff, see, textOf, until, where } from "./lib.mjs"
import { main, open, settled, sound } from "./pages.mjs"
import { live, openNewTerminal, shellWords } from "./terminal.mjs"

const phase = (page) => page.locator("main[data-recording-phase]").first().getAttribute("data-recording-phase", { timeout: 3000 }).catch(() => null)
async function inPhase(page, wanted, what, timeout = 90000) {
  let now = null
  const off = firstOff(page, ["loading", wanted])
  await until(async () => (now = await off.note(await phase(page))) === wanted, timeout, `${what}: the player is ${wanted}`).catch(async (error) => fail(`${error.message}; phase ${now} at ${where(page)}: ${await textOf(page)}${off.seen()}`))
}
const seconds = (text) => text.split(":").reduce((total, part) => total * 60 + Number(part), 0)
async function clock(page) {
  const text = await page.locator("[data-recording-time]").first().innerText({ timeout: 10000 })
  const found = /([\d:]+)\s*\/\s*([\d:]+)/.exec(text)
  check(found, `the player's time reads "${text}"`)
  return { at: seconds(found[1]), total: seconds(found[2]) }
}

/** The rules of the player: locked until the vault password, a wrong one refused, then it plays the recorded shell. */
async function plays(h, page, line, password, what) {
  await inPhase(page, "locked", `${what}: before unlocking`)
  check(!(await page.locator(".terminal-host").innerText().catch(() => "")).includes(line), `${what}: the recorded text shows before the vault is unlocked`)
  const field = page.getByLabel("Vault password")
  await see(page, field, `${what}: the vault password field`)
  await field.fill(`${password}-wrong`)
  await page.getByRole("button", { name: "Unlock" }).click()
  await page.waitForTimeout(4000)
  equal(await phase(page), "locked", `${what}: the player after a wrong vault password`)
  await field.fill(password)
  await page.getByRole("button", { name: "Unlock" }).click()
  await inPhase(page, "ready", `${what}: after unlocking`)
  const toggle = page.locator("[data-recording-toggle]").first()
  await see(page, toggle, `${what}: the play control`)
  const start = await clock(page)
  check(start.total > 0, `${what}: the recording is ${start.total}s long`)
  await page.getByRole("button", { name: /^8(×|x)?$/ }).first().click({ timeout: 10000 }).catch(() => {})
  if ((await toggle.getAttribute("data-recording-toggle")) === "play") await toggle.click()
  await until(async () => (await page.locator(".terminal-host").innerText().catch(() => "")).includes(line), 90000, `${what}: playback shows the recorded line`).catch(async (error) => fail(`${error.message}; the player shows: ${await textOf(page, 300)}`))
  const end = await clock(page)
  check(end.at > 0, `${what}: the playback position stayed at 0`)
  sound(await page.locator("main").last().innerText(), what)
  return end.total
}

await drive(async (h) => {
  const { machineId, windows, tag, vaultPassword } = h.args
  const page = await h.page()

  h.step("create the ENV vault recordings need")
  await open(h, page, "/environment", { what: "/environment" })
  await main(page).getByRole("button", { name: "Create your vault" }).or(main(page).getByText("Create your vault")).first().waitFor({ timeout: 60000 }).catch(async () => fail(`no Create your vault on /environment: ${await textOf(page)}`))
  if (!(await page.locator("#vault-new-password").count())) await main(page).getByRole("button", { name: "Create your vault" }).first().click()
  await page.locator("#vault-new-password").fill(vaultPassword)
  await page.locator("#vault-confirm-password").fill(vaultPassword)
  await page.getByRole("button", { name: "Continue" }).first().click()
  await page.getByRole("checkbox", { name: /I saved my recovery code/ }).or(page.getByText("I saved my recovery code")).first().click({ timeout: 90000 })
  // the vault is derived in a worker and only then saved: wait for the save, not for the button to change its label
  const saved = page.waitForResponse((response) => response.request().method() !== "GET" && new URL(response.url()).pathname === "/api/v1/environment-vault", { timeout: 180000 }).catch(() => null)
  await page.getByRole("button", { name: "Create vault" }).click()
  const stored = await saved
  if (!stored) fail(`the console never saved the new vault: ${await textOf(page)}`)
  check(stored.ok(), `saving the new vault answered ${stored.status()}`)
  await page.waitForTimeout(3000)

  h.step("record a terminal on the machine")
  const terminal = await openNewTerminal(h, h.main, page, machineId, "recording")
  const words = shellWords(windows)
  const record = terminal.page.getByRole("button", { name: "Start recording" }).first()
  await see(terminal.page, record, "the Start recording button")
  await record.click()
  if (await terminal.page.getByLabel("Vault password").isVisible().catch(() => false)) {
    await terminal.page.getByLabel("Vault password").fill(vaultPassword)
    await terminal.page.getByRole("button", { name: "Unlock" }).click()
  }
  await see(terminal.page, terminal.page.locator("[data-terminal-recording]"), "the recording indicator", 60000)
  const line = await live(terminal.page, words, `${tag}r`, "the recorded command")
  await terminal.page.waitForTimeout(3000)
  await terminal.page.getByRole("button", { name: "Stop recording" }).first().click()
  await terminal.page.locator("[data-terminal-recording]").waitFor({ state: "detached", timeout: 60000 }).catch(() => fail("the recording indicator stays after Stop recording"))

  h.step("open the recording from the machine's tab")
  const fromTab = await h.context({ state: h.input.state, label: "tab" })
  const tab = await fromTab.newPage()
  await tab.goto(`${h.origin}/machines/${machineId}/recordings`, { waitUntil: "domcontentloaded" })
  await settled(tab, "the machine's Recordings tab")
  const row = tab.locator("tr[data-recording-id]").first()
  await until(async () => {
    if (await row.count()) return true
    await tab.reload({ waitUntil: "domcontentloaded" })
    await settled(tab, "the machine's Recordings tab")
    return false
  }, 90000, "the machine's Recordings tab lists the recording", 5000)
  const id = await row.getAttribute("data-recording-id")
  // sabotage: the recorded data cannot be fetched
  if (h.args.breakReplay) await fromTab.route(/\/api\/v1\/recordings\/[^/]+\/replay/, (route) => route.fulfill({ status: 503, contentType: "application/json", body: '{"error":{"code":"unavailable","message":"unavailable"}}' }))
  await row.locator(`a[href*="/recordings/${id}"]`).first().click()
  await tab.waitForURL((url) => url.pathname === `/recordings/${id}`, { timeout: 30000 }).catch(async () => fail(`the row did not open /recordings/${id}: at ${where(tab)}`))
  const fromTabLength = await plays(h, tab, line, vaultPassword, "opened from the machine tab")

  h.step("the recording's own address plays under the same rules")
  const direct = await h.context({ state: h.input.state, label: "direct" })
  const own = await direct.newPage()
  const response = await own.goto(`${h.origin}/recordings/${id}`, { waitUntil: "domcontentloaded" })
  check(response && response.status() < 400, `/recordings/<id> answered ${response?.status()}`)
  const directLength = await plays(h, own, line, vaultPassword, "opened by its address")
  equal(directLength, fromTabLength, "the length by its address against the length from the machine tab")

  h.noServerErrors("recording and replay")
  return { length: directLength }
})
