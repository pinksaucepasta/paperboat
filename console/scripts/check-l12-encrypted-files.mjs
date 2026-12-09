// L12: a STORED (offline) Team Inbox request shows no file name to anyone who cannot open it, in the receiving account's console.
// Fixture (the caller makes it first): a teammate ran `pb send` of files to the RECEIVING account's OFFLINE machine, so one stored
// request is pending for that account; STATE is that account's storage state, signed in with an ENV vault the console can unlock.
//   STATE=<receiving account's storage state> CHROME=<Chromium> CONSOLE_ORIGIN=<console origin> TEAM=<workspace slug>
//   EXPECT_NAMES='["a.txt","grüße-ü.txt"]' (the real basenames, in send order, incl. a unicode one)
//   EXPECT_SHA256='["<hex>",…]' VAULT_PASSWORD_FILE=<file with the vault password, mode 600> OUT=<screenshot dir>
//   [REQUEST_ID=<stored request id; default: the newest pending stored request in the API>] node check-l12-encrypted-files.mjs
// Per viewport (1440x900, 390x844) x colour scheme (light, dark), in a new context each:
//   1. /files "Waiting for you": the stored row shows the lock (aria-label "The name is end-to-end encrypted"), "Encrypted file(s)"
//      and a size; no real name or SHA-256 in the page text, the page HTML or any /api/v1/team-inbox/requests* answer.
//   2. ENV unlocked on /environment (password typed from the file, never printed), then Files by client navigation (a reload
//      locks the vault): the row shows the real first name (+ "and N more"); Lock again: "Encrypted file(s)" returns.
//   3. Transfers (data-transfers): a row for the request reads the same; none yet is a NOTE (no history row), not a failure.
//   4. No horizontal scroll, the name is not clipped without an ellipsis, the lock tooltip opens inside the viewport, a
//      screenshot per step (OUT/<step>-<scheme>-<width>.png).
// Read only. Never prints names, hashes, cookies or the password: counts and step names only. Every failure is collected;
// the last line is "RESULT: PASS|FAIL n failures" and the exit code is 1 on any failure.
import { mkdirSync, readFileSync, statSync } from "node:fs"
import { chromium } from "playwright-core"

const need = ["STATE", "CHROME", "CONSOLE_ORIGIN", "TEAM", "EXPECT_NAMES", "EXPECT_SHA256", "VAULT_PASSWORD_FILE", "OUT"]
for (const name of need) if (!process.env[name]) throw new Error(`${name} is not set; see the header of check-l12-encrypted-files.mjs`)
const { STATE, CHROME, CONSOLE_ORIGIN: origin, TEAM: team, VAULT_PASSWORD_FILE, OUT, REQUEST_ID } = process.env
const names = JSON.parse(process.env.EXPECT_NAMES)
const hashes = JSON.parse(process.env.EXPECT_SHA256)
if (!Array.isArray(names) || !names.length || !Array.isArray(hashes)) throw new Error("EXPECT_NAMES and EXPECT_SHA256 must be JSON arrays")
if (statSync(VAULT_PASSWORD_FILE).mode & 0o077) throw new Error("VAULT_PASSWORD_FILE must be mode 600")
const password = readFileSync(VAULT_PASSWORD_FILE, "utf8").replace(/\r?\n$/, "")
mkdirSync(OUT, { recursive: true })

const long = { timeout: Number(process.env.LONG_MS ?? 90000) } // vault cryptography runs in WASM: slow on a loaded host
const escape = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
const leaks = (text) => ({
  names: names.filter((n) => [n, n.normalize("NFC"), n.normalize("NFD")].some((form) => text.includes(form))).length,
  hashes: hashes.filter((h) => text.toLowerCase().includes(String(h).toLowerCase())).length,
})

let failed = 0
let prefix = ""
const log = (ok, step, detail = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"}  ${prefix}${step}${detail ? `  (${detail})` : ""}`)
}
const note = (step) => console.log(`NOTE  ${prefix}${step}`)
// Error texts can quote a selector: never let one carry a name, hash or the password into the log.
const scrub = (error) =>
  [...names.map(escape), ...names, ...hashes.map(String), password].filter(Boolean).reduce((s, secret) => s.replaceAll(secret, "***"), String(error?.message ?? error).split("\n")[0]).slice(0, 120)
const guard = async (step, run) => {
  try {
    await run()
  } catch (error) {
    log(false, step, scrub(error))
  }
}

const browser = await chromium.launch({ executablePath: CHROME })

// The request under test, from the API (the same call the console makes).
const apiContext = await browser.newContext({ storageState: STATE })
await apiContext.addCookies([{ name: "pb-workspace", value: team, url: origin }])
const listed = await apiContext.request.get(`${origin}/api/v1/team-inbox/requests?workspace=${encodeURIComponent(team)}`)
if (!listed.ok()) throw new Error(`GET team-inbox/requests answered ${listed.status()}; is STATE signed in as a member of ${team}?`)
const listedText = await listed.text()
const requests = ((JSON.parse(listedText).data ?? JSON.parse(listedText)).requests ?? [])
const stored = requests
  .filter((r) => (REQUEST_ID ? r.request_id === REQUEST_ID : r.status === "pending" && (r.files ?? []).length === 0 && r.file_count > 0))
  .sort((a, b) => Date.parse(b.created_at ?? 0) - Date.parse(a.created_at ?? 0))
await apiContext.close()
const request = stored[0]
if (!request) throw new Error("no stored pending request found: create the fixture first (offline `pb send` to the receiving account's machine)")
const count = request.file_count
const encryptedText = new RegExp(count > 1 ? `${count} encrypted files` : "Encrypted file", "i")
const transferState = ["sending", "paused", "failed"].includes(request.transfer_state ?? "") && request.status === "approved"
{
  const found = leaks(listedText)
  log((request.files ?? []).length === 0 && !found.names && !found.hashes, "the API list holds no name or SHA-256", `names ${found.names}, hashes ${found.hashes}`)
}

async function combo(width, height, scheme) {
  prefix = `${scheme}/${width}: `
  const context = await browser.newContext({ storageState: STATE, viewport: { width, height }, colorScheme: scheme, reducedMotion: "reduce" })
  await context.addCookies([{ name: "pb-workspace", value: team, url: origin }])
  const page = await context.newPage()
  const bodies = []
  page.on("response", (response) => {
    if (new URL(response.url()).pathname.startsWith("/api/v1/team-inbox/requests")) bodies.push(response.text().catch(() => ""))
  })
  const shot = (step) => page.screenshot({ path: `${OUT}/${step}-${scheme}-${width}.png` }).catch(() => {})
  const waiting = page.locator("div.py-3", { has: page.getByRole("button", { name: "Approve" }) })
  const lockedRow = () => waiting.filter({ hasText: encryptedText })
  const openRow = () => waiting.filter({ hasText: new RegExp(names.map(escape).join("|")) })
  /** Next client navigation: a reload would lock the ENV vault. */
  const go = async (title, path) => {
    const link = page.getByRole("link", { name: title, exact: true }).locator("visible=true").first()
    if (await link.count()) await link.click()
    else if (!(await page.evaluate((p) => (window.next?.router ? (window.next.router.push(p), true) : false), path))) throw new Error(`cannot navigate to ${path} without a reload`)
    await page.waitForURL(`**${path}`, long)
  }
  const layout = async (step, row) => {
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)
    log(overflow <= 0, `${step}: no horizontal scroll`, `${overflow}px`)
    const name = row.locator("span.truncate").first()
    const clip = await name.evaluate((el) => ({ over: el.scrollWidth > el.clientWidth, ellipsis: getComputedStyle(el).textOverflow === "ellipsis", width: el.clientWidth }))
    log(clip.width > 0 && (!clip.over || clip.ellipsis), `${step}: the name is not clipped without an ellipsis`, `width ${clip.width}`)
    const box = await row.boundingBox()
    log(Boolean(box) && box.x >= 0 && box.x + box.width <= width + 0.5, `${step}: the row stays inside the viewport`)
  }
  const tooltip = async (row) => {
    const lock = row.getByLabel("The name is end-to-end encrypted").first()
    const text = page.getByText(/The name is end-to-end encrypted\. It shows/).first()
    await lock.hover()
    let shown = await text.waitFor({ state: "visible", timeout: 5000 }).then(() => true, () => false)
    if (!shown) {
      await lock.focus()
      shown = await text.waitFor({ state: "visible", timeout: 5000 }).then(() => true, () => false)
    }
    const box = shown ? await text.boundingBox() : null
    log(shown && Boolean(box) && box.x >= 0 && box.y >= 0 && box.x + box.width <= width && box.y + box.height <= height, "the lock tooltip opens and fits the viewport", shown ? "" : "did not open")
    await shot("tooltip")
    await page.keyboard.press("Escape")
    await page.mouse.move(0, 0)
  }
  const encryptedStep = async (step) => {
    await page.getByText("Waiting for you").first().waitFor(long)
    await lockedRow().first().waitFor(long)
    const rows = await lockedRow().count()
    if (rows > 1) note(`${step}: ${rows} stored rows read the same; checking the first (rows carry no id)`)
    const row = lockedRow().first()
    const text = (await row.innerText()).replace(/\s+/g, " ")
    log((await row.getByLabel("The name is end-to-end encrypted").count()) >= 1, `${step}: the row has the lock`)
    log(encryptedText.test(text), `${step}: the row reads 'Encrypted file(s)'`)
    log(/send [\d.,]+ (B|kB|KB|MB|GB|TB)\b/.test(text), `${step}: the row shows a size`)
    const body = (await page.locator("body").innerText()) + (await page.content())
    const found = leaks(body)
    log(!found.names && !found.hashes, `${step}: no name or SHA-256 in the page text or HTML`, `names ${found.names}, hashes ${found.hashes}`)
    await layout(step, row)
    return row
  }

  await guard("locked", async () => {
    await page.goto(`${origin}/files`, { waitUntil: "networkidle", timeout: 120000 })
    const row = await encryptedStep("locked")
    await shot("locked")
    await tooltip(row)
  })

  await guard("transfers", async () => {
    const transfers = page.locator("[data-transfers]")
    if (!transferState || !(await transfers.count())) return note("transfers: no history row for this request (it has not started sending)")
    const text = (await transfers.innerText()).replace(/\s+/g, " ")
    log(encryptedText.test(text) && !leaks(text).names, "transfers: the row reads 'Encrypted file(s)' and holds no name")
    await shot("transfers")
  })

  await guard("unlock", async () => {
    await go("Environment", "/environment").catch(async () => page.goto(`${origin}/environment`, { waitUntil: "networkidle" }))
    const field = page.getByLabel("Vault password")
    await field.waitFor(long)
    await field.fill(password)
    await page.getByRole("button", { name: "Unlock", exact: true }).click()
    await page.getByRole("button", { name: "Lock", exact: true }).waitFor(long)
    log(true, "ENV unlocked in this browser")
    await go("Files", "/files")
    await page.getByText("Waiting for you").first().waitFor(long)
    const row = openRow().first()
    await row.waitFor(long)
    const text = (await row.innerText()).replace(/\s+/g, " ")
    const first = names.some((n) => text.includes(n))
    log(first, "unlocked: the row shows a real file name")
    log(count > 1 ? text.includes(`and ${count - 1} more`) : true, "unlocked: the row says 'and N more'", `N ${count - 1}`)
    log((await row.getByLabel("The name is end-to-end encrypted").count()) === 0, "unlocked: the lock is gone")
    await layout("unlocked", row)
    await shot("unlocked")
  })

  await guard("relocked", async () => {
    await go("Environment", "/environment")
    await page.getByRole("button", { name: "Lock", exact: true }).click()
    await page.getByLabel("Vault password").waitFor(long)
    await go("Files", "/files")
    await encryptedStep("relocked")
    await shot("relocked")
  })

  const sniffed = leaks((await Promise.all(bodies)).join("\n"))
  log(bodies.length > 0 && !sniffed.names && !sniffed.hashes, "no name or SHA-256 in any team-inbox/requests answer", `${bodies.length} answers, names ${sniffed.names}, hashes ${sniffed.hashes}`)
  await context.close()
}

for (const [width, height] of [[1440, 900], [390, 844]])
  for (const scheme of ["light", "dark"]) await combo(width, height, scheme).catch((error) => log(false, "run", scrub(error)))
prefix = ""
await browser.close()
console.log(`RESULT: ${failed ? "FAIL" : "PASS"} ${failed} failures`)
process.exit(failed ? 1 : 0)
