// Headless check of the Environment page's places (F10-06): one list of every variable with what each is set for, the value
// one machine uses, .env import, copy, move, search and change, on a console with ONE account that owns at least one machine
// and has no environment password yet (or whose password is in PASSWORD_FILE).
//   ORIGIN=<console origin> STATE=<storage state> PW_CHROMIUM=<chromium> [PW_MODULE=<playwright-core index.mjs>] \
//     [WORKSPACE=<team id>] [PASSWORD_FILE=<mode 600 file keeping the password>] node check-env-places.mjs
// Its variables are named PB_PLACES_<random>_* and removed at the end. No value or password is printed, and none may be in a
// request or stay on the page. It also counts the requests each step makes and fails when a list needs more than one read.
import { randomBytes } from "node:crypto"
import { existsSync, readFileSync, writeFileSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const { ORIGIN: origin, STATE, PW_CHROMIUM: executablePath, PASSWORD_FILE, WORKSPACE = "personal" } = process.env
for (const [name, value] of Object.entries({ ORIGIN: origin, STATE, PW_CHROMIUM: executablePath }))
  if (!value) throw new Error(`${name} is not set; see the header of check-env-places.mjs`)
const long = { timeout: Number(process.env.LONG_MS ?? 90000) }
const kept = PASSWORD_FILE && existsSync(PASSWORD_FILE) ? readFileSync(PASSWORD_FILE, "utf8").trim() : undefined
const password = kept ?? `pw-${randomBytes(9).toString("hex")}`
if (PASSWORD_FILE && !kept) writeFileSync(PASSWORD_FILE, password, { mode: 0o600 })
const prefix = `PB_PLACES_${randomBytes(3).toString("hex").toUpperCase()}`
const secret = () => `value-${randomBytes(9).toString("hex")}`
const secrets = [password]

const browser = await chromium.launch({ executablePath })
const context = await browser.newContext({ storageState: STATE, viewport: { width: 1280, height: 1000 } })
await context.addCookies([{ name: "pb-workspace", value: WORKSPACE, url: origin }])
const page = await context.newPage()
const sent = []
let asked = []
page.on("request", (request) => {
  sent.push(`${request.url()}\n${request.postData() ?? ""}`)
  const path = new URL(request.url()).pathname
  if (path.startsWith("/api/v1/env")) asked.push(`${request.method()} ${path.slice(8)}`)
})
const button = (name) => page.getByRole("button", { name, exact: true })
const tab = (name) => page.locator("main").getByRole("link", { name, exact: true }).click()
const dialog = () => page.locator("[data-slot=dialog-content], [data-slot=alert-dialog-content]")
const row = (name) => page.locator(`[data-variable="${name}"]`)
const check = (ok, message) => {
  if (!ok) throw new Error(message)
}
const closed = () => dialog().waitFor({ state: "detached", ...long })
const action = async (target, name) => {
  await target.getByRole("button", { name: /^Actions for / }).click()
  await page.getByRole("menuitem", { name }).click()
}
let failed = 0
async function step(name, run) {
  const started = Date.now()
  asked = []
  try {
    const detail = await run()
    console.log(
      `PASS  ${name}  (${Math.round((Date.now() - started) / 1000)} s, ${asked.length} requests${detail ? `, ${detail}` : ""})`,
    )
  } catch (error) {
    failed++
    if (process.env.SHOT_DIR)
      await page.screenshot({ path: `${process.env.SHOT_DIR}/fail-places-${failed}.png` }).catch(() => {})
    console.log(
      `FAIL  ${name}  (${String(error.message ?? error)
        .split("\n")[0]
        .slice(0, 200)})`,
    )
    throw error
  }
}

try {
  const me = (await (await context.request.get(`${origin}/api/v1/me`)).json()).data
  const machines = (
    await (await context.request.get(`${origin}/api/v1/machines?workspace=${WORKSPACE}&limit=50`)).json()
  ).data.items
  const machine = machines.find((entry) => entry.owner_account === me.id)
  if (!machine) throw new Error("the account owns no machine in this workspace")

  await step("the variables are set up, or unlocked", async () => {
    await page.goto(`${origin}/environment`)
    await page.waitForLoadState("networkidle").catch(() => {})
    const fresh = page.getByText("Choose an environment password", { exact: true })
    const locked = page.getByLabel("Environment password").filter({ visible: true })
    await (kept ? locked : fresh.or(locked)).first().waitFor(long)
    if (await fresh.isVisible()) {
      await page.locator("#vault-new-password").fill(password)
      await page.locator("#vault-confirm-password").fill(password)
      await button("Continue").click()
      await page.getByRole("checkbox").check(long)
      await button("Finish").click()
    } else {
      await locked.fill(password)
      await button("Unlock").click()
    }
    await button("Add variable").first().waitFor(long)
  })

  await step(
    "a .env file pasted into the name field opens the import, which names what it sets and what it skips",
    async () => {
      await button("Add variable").first().click()
      const [a, b] = [secret(), secret()]
      secrets.push(a, b)
      await page.locator("#env-name").focus()
      await page.evaluate((text) => {
        const data = new DataTransfer()
        data.setData("text/plain", text)
        document.activeElement.dispatchEvent(
          new ClipboardEvent("paste", { clipboardData: data, bubbles: true, cancelable: true }),
        )
      }, `# app\n${prefix}_A=${a}\nexport ${prefix}_B="${b}\nsecond line"\nPAPERBOAT_TOKEN=${a}\nnot a line\n`)
      await dialog().getByRole("heading", { name: "Import .env" }).waitFor(long)
      const preview = page.locator("[data-import-preview]")
      await preview.getByText(`${prefix}_B`).waitFor(long)
      await preview.getByText(/^Line 5 skipped \(PAPERBOAT_TOKEN\)/).waitFor()
      await preview.getByText(/^Line 6 skipped/).waitFor()
      check(!(await preview.innerText()).includes(a), "the preview shows a value")
      asked = []
      await button("Import 2 variables").click()
      await closed()
      await row(`${prefix}_A`).waitFor(long)
      await row(`${prefix}_B`).waitFor(long)
      const writes = asked.filter((request) => request.startsWith("PUT") && request.endsWith("/records"))
      check(writes.length === 1, `the import made ${writes.length} writes`)
      check(asked.length <= 10, `the import made ${asked.length} requests: ${asked.join(", ")}`)
    },
  )

  await step("a value set for one machine is listed next to the one for all your machines", async () => {
    await action(row(`${prefix}_A`), "Set differently on a machine")
    check((await page.locator("#env-name").inputValue()) === `${prefix}_A`, "the name is not filled in")
    const value = secret()
    secrets.push(value)
    await page.locator("#env-value").fill(value)
    check(
      (await page.locator("#env-value").evaluate((field) => getComputedStyle(field).webkitTextSecurity)) === "disc",
      "the typed value is readable at once",
    )
    await button("Show value").click()
    check(
      (await page.locator("#env-value").evaluate((field) => getComputedStyle(field).webkitTextSecurity)) === "none",
      "the eye does not show it",
    )
    check(await button("Save").isDisabled(), "Save is enabled before a machine is chosen")
    await dialog().getByText("Choose machine").click()
    await page
      .getByPlaceholder(/^Search/)
      .last()
      .fill(machine.alias)
    await page.getByRole("option", { name: machine.alias }).first().click()
    await button("Save").click()
    await closed()
    await row(`${prefix}_A`).nth(1).waitFor(long)
    check(
      (await row(`${prefix}_A`).first().innerText()).includes(`${machine.alias} only`),
      "the closest value is not first",
    )
    check((await row(`${prefix}_A`).nth(1).innerText()).includes("All your machines"), "the other value lost its place")
  })

  await step("one machine shows each name once, with the value it uses and what that replaces", async () => {
    await page.locator("header").getByText("All machines").click()
    await page
      .getByPlaceholder(/^Search/)
      .last()
      .fill(machine.alias)
    await page.getByRole("option", { name: machine.alias }).first().click()
    await page.waitForURL(/machine=/, long)
    // The list of all machines (one row per place) stays up until the machine's own is there.
    await row(`${prefix}_A`).filter({ hasText: "instead of all your machines" }).waitFor(long)
    check((await row(`${prefix}_A`).count()) === 1, "the name is listed twice")
    const text = await row(`${prefix}_A`).innerText()
    check(
      text.includes(`${machine.alias} only`) && text.includes("instead of all your machines"),
      `the row says: ${text}`,
    )
    check((await row(`${prefix}_B`).innerText()).includes("All your machines"), "a value for all machines is missing")
    await page.locator("header").getByText(machine.alias).click()
    await page.getByRole("option", { name: "All machines" }).click()
    await row(`${prefix}_A`).nth(1).waitFor(long)
  })

  await step("search finds a variable by its name and by its place", async () => {
    const search = page.getByPlaceholder("Search variables")
    await search.fill(`${prefix}_B`.toLowerCase())
    await row(`${prefix}_A`).first().waitFor({ state: "detached" })
    check((await row(`${prefix}_B`).count()) === 1, "the name is not found")
    await search.fill(`${machine.alias} only`)
    await row(`${prefix}_B`).waitFor({ state: "detached" })
    check((await row(`${prefix}_A`).count()) === 1, "the place is not found")
    await search.fill("no such variable")
    await page.getByText("No variables match “no such variable”.").waitFor()
    await search.fill("")
    check(asked.length === 0, `searching asked the server: ${asked.join(", ")}`)
  })

  await step("a saved value can be changed and not read: the row says why", async () => {
    const hidden = page.getByRole("button", { name: `Change ${prefix}_B, all your machines` })
    await hidden.hover()
    await page.getByText("Encrypted, so a saved value can’t be shown here. Click to change it.").first().waitFor()
    await hidden.click()
    check((await page.locator("#env-value").inputValue()) === "", "the dialog holds a value")
    const value = secret()
    secrets.push(value)
    await page.locator("#env-value").fill(value)
    await page.locator("#env-value").press("Enter")
    await closed()
  })

  await step("a variable moves to one machine without being typed again", async () => {
    await action(row(`${prefix}_B`), "Copy or move")
    await dialog().getByText("Choose machine").click()
    await page
      .getByPlaceholder(/^Search/)
      .last()
      .fill(machine.alias)
    await page.getByRole("option", { name: machine.alias }).first().click()
    await button("Move").click()
    await closed()
    await page.waitForTimeout(500)
    check((await row(`${prefix}_B`).count()) === 1, "the variable is in two places after a move")
    check((await row(`${prefix}_B`).innerText()).includes(`${machine.alias} only`), "the variable did not move")
  })

  await step("a copy keeps both", async () => {
    await action(row(`${prefix}_B`), "Copy or move")
    await button("Copy").click()
    await closed()
    await row(`${prefix}_B`).nth(1).waitFor(long)
  })

  await step("the variables stay unlocked over a page load, until Lock", async () => {
    await page.goto(`${origin}/environment`)
    await row(`${prefix}_A`).first().waitFor(long)
    await button("Lock").click()
    await page.getByLabel("Environment password").filter({ visible: true }).waitFor(long)
    await page.reload()
  })

  await step("opening the list after an unlock is one read of the variables", async () => {
    await page.getByLabel("Environment password").filter({ visible: true }).waitFor(long)
    await page.waitForLoadState("networkidle").catch(() => {})
    await page.getByLabel("Environment password").filter({ visible: true }).fill(password)
    asked = []
    await button("Unlock").click()
    await row(`${prefix}_A`).first().waitFor(long)
    await page.waitForTimeout(1500)
    const reads = asked.filter((request) => request === "GET environment/records")
    check(reads.length === 1, `the list was read ${reads.length} times`)
    check(!asked.some((request) => request.includes("/scopes/")), "places are still read one by one")
    asked = []
    await page.waitForTimeout(8000)
    check(asked.length === 0, `the idle page asks: ${asked.join(", ")}`)
  })

  await step("the variables are removed", async () => {
    for (let left = await page.locator(`[data-variable^="${prefix}"]`).count(); left; left--) {
      await action(page.locator(`[data-variable^="${prefix}"]`).first(), "Remove")
      await dialog().getByRole("button", { name: "Remove", exact: true }).click()
      await closed()
      await page.waitForFunction(
        ([start, most]) => document.querySelectorAll(`[data-variable^="${start}"]`).length < most,
        [prefix, left],
        long,
      )
    }
  })

  await step("no value or password was sent, or is left on the page", async () => {
    const all = sent.join("\n")
    const leaked = secrets.filter((value) => all.includes(value) || all.includes(encodeURIComponent(value)))
    check(!leaked.length, `${leaked.length} secret(s) were sent`)
    const html = await page.content()
    check(!secrets.some((value) => html.includes(value)), "a secret is on the page")
  })
} catch (error) {
  if (!failed) {
    failed++
    console.log(`FAIL  setup  (${String(error.message ?? error).split("\n")[0]})`)
  }
} finally {
  await browser.close()
}
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
