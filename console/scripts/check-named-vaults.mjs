// Headless check for F26-04 / F10-08 (named ENV vaults, the Environment page's Vaults tab) on a live console, with one
// throwaway account (tools/device-smoke/fresh_account.mjs signup DIR). Sets up its variables in the browser, then: New vault
// makes a named vault and opens its page, a variable is added (its value never reaches the server), it is listed there and
// not among the account's variables, it is removed, the vault is deleted after its name is typed. Nothing secret is printed.
//   ORIGIN=<console origin> STATE=<storage state> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] \
//     [PASSWORD_FILE=<mode 600 file keeping the ENV password for reruns>] [SHOT_DIR=<dir>] node check-named-vaults.mjs
// TEAM=<team id> runs it in that team's workspace instead: the account must own the team (final_fixtures.py makes one with the
// paid entitlement); the check turns the team's variables on first when they are off, so the new vault is wrapped for the team too.
// They are left on (the fixture's team is removed with its account); the check's own named vault is deleted.
import { randomBytes } from "node:crypto"
import { existsSync, readFileSync, writeFileSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { ORIGIN: origin, STATE, PW_CHROMIUM: executablePath, PASSWORD_FILE, TEAM } = process.env
const ws = TEAM ?? "personal"
for (const [name, value] of Object.entries({ ORIGIN: origin, STATE, PW_CHROMIUM: executablePath }))
  if (!value) throw new Error(`${name} is not set; see the header of check-named-vaults.mjs`)
const long = { timeout: Number(process.env.LONG_MS ?? 90000) } // vault cryptography runs in WASM
const kept = PASSWORD_FILE && existsSync(PASSWORD_FILE) ? readFileSync(PASSWORD_FILE, "utf8").trim() : undefined
const password = kept ?? `pw-${randomBytes(9).toString("hex")}`
if (PASSWORD_FILE && !kept) writeFileSync(PASSWORD_FILE, password, { mode: 0o600 })
const suffix = randomBytes(3).toString("hex")
const vault = `check-${suffix}`
const variable = `PB_VAULT_${suffix.toUpperCase()}`
const secret = `value-${randomBytes(9).toString("hex")}`

const browser = await chromium.launch({ executablePath })
const context = await browser.newContext({ storageState: STATE, viewport: { width: 1280, height: 1000 } })
if (TEAM) await context.addCookies([{ name: "pb-workspace", value: TEAM, url: origin }])
const page = await context.newPage()
const sent = []
page.on("request", (request) => sent.push(`${request.url()}\n${request.postData() ?? ""}`))
const button = (name) => page.getByRole("button", { name, exact: true })
const dialog = () => page.locator("[data-slot=dialog-content], [data-slot=alert-dialog-content]")
const api = (path, init) =>
  context.request.fetch(`${origin}/api/v1/${path}`, { ...init, headers: { origin, ...init?.headers } })
let failed = 0

async function step(name, run) {
  const started = Date.now()
  try {
    const detail = await run()
    console.log(`PASS  ${name}  (${Math.round((Date.now() - started) / 1000)} s${detail ? `, ${detail}` : ""})`)
  } catch (error) {
    failed++
    if (process.env.SHOT_DIR)
      await page.screenshot({ path: `${process.env.SHOT_DIR}/fail-${failed}.png`, fullPage: true }).catch(() => {})
    console.log(
      `FAIL  ${name}  (${String(error.message ?? error)
        .split("\n")[0]
        .slice(0, 160)})`,
    )
  }
}
const check = (ok, message) => {
  if (!ok) throw new Error(message)
}
/** Opens one of the page's tabs without a page load, which would lock the variables. */
const tab = (name) => page.locator("main").getByRole("link", { name, exact: true }).click()
const row = (name) => page.locator(`[data-variable="${name}"]`)

try {
  await step("ENV is set up in the browser (or unlocked) and the Environment page opens", async () => {
    await page.goto(`${origin}/environment`)
    // The static shell shows an unlock-like card until the vault answer lands: decide only after it.
    await page.waitForLoadState("networkidle").catch(() => {})
    const locked = page.locator('input[name="vault-password"]')
    const fresh = page.getByText("Choose an environment password", { exact: true })
    // Without a kept password the account has no vault yet (or opens it by itself): the shell's unlock card is not the
    // answer, and its button stays disabled until the vault is read.
    await (kept || TEAM ? locked.or(fresh) : fresh).or(button("Add variable")).first().waitFor(long)
    if (await fresh.isVisible()) {
      // A form filled before React hydrates is cleared: fill, wait, and fill again until the text stays.
      for (const field of ["#vault-new-password", "#vault-confirm-password"]) {
        for (let tries = 0; tries < 5; tries++) {
          await page.locator(field).fill(password)
          await page.waitForTimeout(1500)
          if ((await page.locator(field).inputValue()) === password) break
        }
      }
      await button("Continue").click()
      await page
        .locator("code", { hasText: /^pbvr1-/ })
        .first()
        .waitFor(long)
      await page.getByRole("checkbox").check()
      await button("Finish").click()
    } else if (await locked.isVisible()) {
      await locked.fill(password)
      await button("Unlock").click()
    }
    await button("Add variable").waitFor(long)
  })
  if (TEAM) {
    await step(
      "the team's variables are on (turned on here when they are off), so a vault can be wrapped for the team",
      async () => {
        await tab("Settings")
        const on = button("Turn on…")
        await on.or(page.locator("[data-team-access] [data-member]")).first().waitFor(long)
        if (await on.isVisible()) {
          await on.click()
          await dialog().getByRole("button", { name: "Turn on", exact: true }).click()
          await page.locator("[data-team-access] [data-member]").first().waitFor(long)
          return "turned on"
        }
      },
    )
  }
  await step("the Vaults tab offers New vault", async () => {
    await tab("Vaults")
    await button("New vault").waitFor(long)
  })
  await step("New vault makes a named vault, whose page opens empty", async () => {
    await button("New vault").click()
    await page.locator("#vault-name").fill(vault)
    await dialog().getByRole("button", { name: "Create", exact: true }).click()
    await dialog().waitFor({ state: "detached", ...long })
    await page.getByRole("heading", { name: vault, level: 1 }).waitFor(long)
    check(new URL(page.url()).pathname === `/environment/vaults/${vault}`, `the page is ${page.url()}`)
    await page.getByText("No variables yet.").waitFor(long)
    await page.getByText("No recipe reads this vault").waitFor()
    const made = await api(`workspaces/${ws}/env-vaults/${vault}`)
    check(made.status() === 200, `the server answers ${made.status()} for the vault`)
    const kinds = (await made.json()).data.vault.wraps.map((w) => w.recipient_kind)
    check(
      kinds.includes("account") && (!TEAM || kinds.includes("team")),
      `the vault is wrapped for: ${kinds.join(", ")}`,
    )
  })
  await step("a variable added to the vault is listed, and its value never reaches the server", async () => {
    await button("Add variable").click()
    await page.locator("#env-name").fill(variable)
    await page.locator("#env-value").fill(secret)
    await button("Save").click()
    await row(variable).waitFor(long)
    check(!sent.some((request) => request.includes(secret)), "the value was sent in the clear")
    const stored = await (await api(`workspaces/${ws}/env-vaults/${vault}`)).json()
    check(
      stored.data.vault.revision >= 1 && !JSON.stringify(stored).includes(secret),
      "the server's copy is not sealed",
    )
  })
  await step("the account's own variables do not hold it, and the vault keeps it", async () => {
    await page.getByRole("link", { name: "Environment", exact: true }).last().click() // the breadcrumb, back to Vaults
    await tab("Variables")
    await button("Add variable").waitFor(long)
    await page.waitForTimeout(1500)
    check((await row(variable).count()) === 0, "the vault's variable is among the account's")
    await tab("Vaults")
    await page.getByRole("link", { name: vault, exact: true }).click()
    await row(variable).waitFor(long)
  })
  await step("a variable is removed from the vault", async () => {
    await page.getByRole("button", { name: new RegExp(`^Actions for ${variable}`) }).click()
    await page.getByRole("menuitem", { name: "Remove…" }).click()
    await dialog().getByRole("button", { name: "Remove", exact: true }).click()
    await page.getByText("No variables yet.").waitFor(long)
  })
  await step("the vault is deleted after its name is typed, and the list of vaults is shown again", async () => {
    await button("Delete").click()
    const confirm = dialog().getByRole("button", { name: "Delete", exact: true })
    check(await confirm.isDisabled(), "Delete is enabled before the name is typed")
    await dialog().locator("#confirm-name").fill(vault)
    await confirm.click()
    await dialog().waitFor({ state: "detached", ...long })
    await button("New vault").waitFor(long)
    await page.getByRole("link", { name: vault, exact: true }).waitFor({ state: "detached", ...long })
    check((await api(`workspaces/${ws}/env-vaults/${vault}`)).status() === 404, "the server still has the vault")
  })
} finally {
  await api(`workspaces/${ws}/env-vaults/${vault}`, { method: "DELETE" }).catch(() => {})
  await browser.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
