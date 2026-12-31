// Browser check: a passkey opens the vault. The real vault WASM, Chrome's virtual authenticator with PRF, and a stand-in for
// the server's vault that every browser context of one account shares, against scripts/pages-stub.mjs:
//   ORIGIN=http://localhost:3171 PW_MODULE=... PW_CHROMIUM=... [SHOTS=<dir>] node scripts/check-vault-passkeys.mjs
// ORIGIN is a name, not an address: no passkey belongs to an IP address.
import { createHash } from "node:crypto"
import { mkdirSync } from "node:fs"
import { complete, schemaOf } from "./pages-stub.mjs"
import { account as signInAccount, servePasskeys } from "./passkeys-stub.mjs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const origin = process.env.ORIGIN ?? "http://localhost:3171"
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })
let failed = 0
const pass = (name, ok, note = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"} ${name}${note ? ` — ${note}` : ""}`)
}
const password = "a long enough password"
const issuer = "https://api.example.test"
const { data: me } = await (
  await fetch(`${process.env.STUB ?? "http://127.0.0.1:4171"}/v1/me`, { headers: { cookie: "pb-dev-session=rows" } })
).json()

/** The account on the server. `sent`: every request's body, in which no secret may be. */
const account = () => ({ vault: null, passkeys: [], answered: false, sent: [] })

async function serve(context, server) {
  const json = (route, path, data) =>
    route.fulfill({ json: complete(schemaOf(path, "get"), { data }), headers: { etag: '"1"' } })
  const passkeys = (route) =>
    route.fulfill({ json: { data: { passkeys: server.passkeys, offer_answered: server.answered } } })
  context.on("request", (request) => server.sent.push(`${request.url()} ${request.postData() ?? ""}`))
  await context.route(/\/api\/v1\/environment-vault(\?|$)/, (route) => {
    if (route.request().method() === "PUT") {
      const body = route.request().postDataJSON()
      const raw = Buffer.from(body.envelope, "base64url")
      server.vault = {
        issuer,
        account_id: me.id,
        generation: (server.vault?.generation ?? 0) + 1,
        document_id: `sha256:${createHash("sha256").update(raw).digest("hex")}`,
        envelope: body.envelope,
      }
      for (const wrapped of body.passkeys ?? [])
        Object.assign(server.passkeys.find(({ id }) => id === wrapped.id) ?? {}, wrapped)
      return route.fulfill({ json: { data: server.vault } })
    }
    return route.fulfill({ json: { data: { issuer, vault: server.vault } } })
  })
  await context.route(/\/api\/v1\/environment-vault\/passkey-offer\/answer/, (route) => {
    server.answered = true
    return passkeys(route)
  })
  await context.route(/\/api\/v1\/environment-vault\/passkeys/, (route) => {
    const request = route.request()
    const id = decodeURIComponent(new URL(request.url()).pathname.split("/")[5] ?? "")
    const one = server.passkeys.find((passkey) => passkey.id === id)
    if (request.method() === "PATCH") one.name = request.postDataJSON().name
    else if (request.method() === "DELETE") server.passkeys = server.passkeys.filter((passkey) => passkey !== one)
    else if (request.method() === "POST" && one) one.last_used_at = new Date().toISOString()
    else if (request.method() === "POST") {
      const { document_id, ...passkey } = request.postDataJSON()
      if (document_id !== server.vault.document_id) return route.fulfill({ status: 409, json: { error: {} } })
      server.passkeys = [...server.passkeys, { ...passkey, created_at: new Date().toISOString(), last_used_at: null }]
      server.answered = true
    }
    return passkeys(route)
  })
  await context.route(/\/api\/v1\/environment\/grants/, (route) => json(route, "environment/grants", { grants: [] }))
  await context.route(/\/api\/v1\/environment\/records/, (route) => json(route, "environment/records", { items: [] }))
}

const wide = { width: 1280, height: 900 }
const narrow = { width: 360, height: 780 }
const browser = await chromium.launch({ executablePath: process.env.PW_CHROMIUM })

/** A new browser of the account, with an authenticator of its own (`prf: null`: none). */
async function open(server, { prf = true, webauthn = true, own } = {}) {
  const context = await browser.newContext({ viewport: wide, colorScheme: "light", reducedMotion: "reduce" })
  await context.addCookies([
    { name: "pb-dev-session", value: "rows", url: origin },
    { name: "pb-workspace", value: "personal", url: origin },
  ])
  if (!webauthn) await context.addInitScript(() => delete window.PublicKeyCredential)
  await serve(context, server)
  if (own) {
    await context.addCookies([{ name: "pb-stub", value: "selfhost", url: origin }])
    await servePasskeys(context, own, "auth")
  }
  const page = await context.newPage()
  page.setDefaultTimeout(30_000)
  page.on("pageerror", (error) => pass("no page error", false, error.message.slice(0, 200)))
  const cdp = await context.newCDPSession(page)
  await cdp.send("WebAuthn.enable")
  const authenticator = async (hasPrf) =>
    (
      await cdp.send("WebAuthn.addVirtualAuthenticator", {
        options: {
          protocol: "ctap2",
          ctap2Version: "ctap2_1",
          transport: "internal",
          hasResidentKey: true,
          hasUserVerification: true,
          isUserVerified: true,
          automaticPresenceSimulation: true,
          hasPrf,
        },
      })
    ).authenticatorId
  return { context, page, cdp, authenticator, id: await authenticator(prf) }
}

async function visit(page, path) {
  await page.goto(`${origin}${path}`, { timeout: 90_000 })
  await page.waitForFunction(
    () =>
      !document.querySelector(".shell-delay") &&
      [...document.querySelectorAll("button, input")]
        .filter((element) => element.checkVisibility())
        .every((element) => Object.keys(element).some((key) => key.startsWith("__reactProps"))),
    undefined,
    { timeout: 90_000 },
  )
}

const button = (at, name) => at.getByRole("button", { name, exact: true })
const field = (at) => at.getByLabel("Environment password", { exact: true })
const opened = (page) => button(page, "Lock").waitFor()
const shown = (locator) =>
  locator
    .first()
    .waitFor({ timeout: 15_000 })
    .then(
      () => true,
      () => false,
    )
/** The four pictures of what is on the page now, without reloading it. */
async function picture(page, name) {
  if (!shots) return
  for (const scheme of ["light", "dark"])
    for (const viewport of [wide, narrow]) {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" })
      await page.setViewportSize(viewport)
      await page.waitForTimeout(400)
      await page.screenshot({ path: `${shots}/${name}-${scheme}-${viewport.width}.png` })
    }
  await page.emulateMedia({ colorScheme: "light", reducedMotion: "reduce" })
  await page.setViewportSize(wide)
}
/** The next prompt of `kind` ("create" or "get") is closed by the person: what every browser then answers. */
const closePrompt = (page, kind) =>
  page.evaluate((kind) => {
    navigator.credentials[kind] = () => {
      delete navigator.credentials[kind]
      return Promise.reject(new DOMException("The operation either timed out or was not allowed.", "NotAllowedError"))
    }
  }, kind)
async function lock(page, path = "/environment") {
  await page.evaluate(() => localStorage.removeItem("pb-vault"))
  await visit(page, path)
}
async function unlock(page) {
  await field(page).fill(password)
  await button(page, "Unlock").click()
  await opened(page)
}
/** Everything up to the end of the recovery code's step. */
async function setUp(page) {
  await visit(page, "/environment")
  await page.locator("#vault-new-password").fill(password)
  await page.locator("#vault-confirm-password").fill(password)
  await button(page, "Continue").click()
  await page.getByRole("checkbox").check()
  await button(page, "Finish").click()
}
/** Whether the open panel stands 8 px from both edges of a phone. */
async function fillsPhone(page, name) {
  await page.setViewportSize(narrow)
  await page.waitForTimeout(400)
  const box = await page.locator('[data-slot="popover-content"]').boundingBox()
  const gaps = [box.x, narrow.width - box.x - box.width]
  pass(
    `on a phone ${name} is 8 px from both edges`,
    gaps.every((gap) => Math.abs(gap - 8) <= 0.5),
    gaps.join(" "),
  )
  await page.setViewportSize(wide)
}
const bell = (page, waiting) =>
  page.getByRole("button", { name: waiting ? /^Requests, \d+ waiting$/ : /^Requests/ }).first()
const offer = (page) => page.getByText("Unlock your vault with a passkey", { exact: true })
/** Opens the bell and says whether a passkey is offered there. */
async function offeredInBell(page) {
  await page.waitForTimeout(1500) // the passkeys are read once the vault is open
  await bell(page).click()
  const tab = page.getByRole("tab", { name: /^Passkey/ })
  const there = (await tab.count()) > 0
  if (there) await tab.click()
  const said = there && (await shown(offer(page)))
  if (!said) await page.keyboard.press("Escape")
  return said
}

async function section(name, run) {
  try {
    await run()
  } catch (error) {
    pass(
      name,
      false,
      String(error.message ?? error)
        .split("\n")
        .slice(0, 3)
        .join(" ")
        .slice(0, 400),
    )
  }
}

await section("Not now", async () => {
  const server = account()
  const first = await open(server)
  await setUp(first.page)
  pass("setup offers a passkey after the recovery code", await shown(button(first.page, "Not now")))
  pass("the vault exists before the offer is answered", server.vault?.generation === 1)
  await picture(first.page, "setup-offer")
  await button(first.page, "Not now").click()
  await opened(first.page)
  pass("Not now leads to the open vault", true)
  await first.page.waitForTimeout(500)
  pass("Not now is kept on the account", server.answered)
  pass("the bell does not offer it again", !(await offeredInBell(first.page)))
  const second = await open(server)
  await visit(second.page, "/environment")
  pass(
    "without a passkey the card is as before",
    (await button(second.page, "Unlock with passkey").count()) === 0 && (await field(second.page).isVisible()),
  )
  await unlock(second.page)
  pass("nor in another browser", !(await offeredInBell(second.page)))
  await Promise.all([first.context.close(), second.context.close()])
})

await section("the page closed at the offer", async () => {
  const server = account()
  const { context, page } = await open(server)
  await setUp(page)
  await button(page, "Not now").waitFor()
  await visit(page, "/environment")
  await opened(page)
  pass("a page closed at the offer leaves a usable vault", true)
  await context.close()
})

await section("a passkey made during setup", async () => {
  const server = account()
  const { context, page } = await open(server)
  await setUp(page)
  await button(page, "Add passkey").click()
  await page.locator("#passkey-name").waitFor()
  pass("setup asks for no second password", (await page.locator("input[type=password]").count()) === 0)
  await button(page, "Save").click()
  await opened(page)
  pass("a passkey made during setup is saved", server.passkeys.length === 1, server.passkeys[0]?.name)
  await lock(page)
  await button(page, "Unlock with passkey").click()
  await opened(page)
  pass("and opens the vault", true)
  await lock(page, "/environment/vaults")
  await button(page, "New vault").first().click()
  const inside = page.getByRole("dialog")
  await button(inside, "Unlock with passkey").waitFor()
  pass(
    "in a dialog the form has no title of its own",
    !(await inside.getByText("Unlock your variables", { exact: true }).isVisible()),
  )
  await picture(page, "unlock-dialog")
  await context.close()
})

await section("the whole way", async () => {
  const server = account()
  const maker = await open(server)
  await setUp(maker.page)
  await button(maker.page, "Not now").waitFor()
  await maker.context.close() // never answered, as a vault made by pb

  const { context, page, cdp, id } = await open(server)
  await visit(page, "/environment")
  await field(page).waitFor()
  pass("nothing has the focus by itself", await page.evaluate(() => document.activeElement === document.body))
  pass("a password manager can fill it", (await field(page).getAttribute("autocomplete")) === "current-password")
  await picture(page, "unlock-without-passkey")
  await field(page).fill("wrong")
  await button(page, "Unlock").click()
  pass("a wrong password on the card is said", await shown(page.getByText("That password isn’t right.")))
  await picture(page, "unlock-wrong")
  pass("without a reference", (await page.locator("[data-error-reference]").count()) === 0)
  await unlock(page)
  await bell(page, true).waitFor()
  pass("the bell offers a passkey once the vault is open", await offeredInBell(page))
  await fillsPhone(page, "the bell")
  await picture(page, "bell-offer")
  await button(page.getByRole("dialog"), "Add passkey").click()
  const dialog = page.getByRole("dialog").filter({ has: page.locator("#passkey-password") })
  await dialog.locator("#passkey-password").fill("wrong")
  await button(dialog, "Continue").click()
  pass("a wrong password is refused", await shown(page.getByText("That password isn’t right.")))
  pass(
    "before the browser asks",
    (await cdp.send("WebAuthn.getCredentials", { authenticatorId: id })).credentials.length === 0,
  )
  await button(dialog, "Cancel").click()

  await visit(page, "/environment/settings")
  await page.getByText("No passkeys", { exact: true }).waitFor()
  await button(page, "Add passkey").click()
  await dialog.locator("#passkey-password").fill(password)
  await picture(page, "add-password")
  await closePrompt(page, "create")
  await button(dialog, "Continue").click()
  await page.waitForTimeout(4000)
  await button(dialog, "Continue").waitFor()
  pass("a prompt that was closed leaves the form", (await dialog.locator(".text-destructive").count()) === 0)
  await button(dialog, "Continue").click()
  const name = page.locator("#passkey-name")
  await name.waitFor()
  pass("the name has a default", (await name.inputValue()) !== "", await name.inputValue())
  pass("nothing is saved before the name", server.passkeys.length === 0)
  await picture(page, "add-name")
  await name.fill("Work laptop")
  await button(page, "Save").click()
  await button(page, "Actions for Work laptop").waitFor()
  pass("the list has it", await shown(page.getByText("Never used")))
  await button(page, "Add passkey").click()
  await dialog.locator("#passkey-password").fill(password)
  await button(dialog, "Continue").click()
  pass(
    "the same device is refused a second one",
    await shown(page.getByText("This device already has a passkey for your vault.")),
  )
  await button(dialog, "Cancel").click()

  await visit(page, "/environment/settings")
  pass("a reload keeps the vault open and the list", await shown(button(page, "Actions for Work laptop")))
  await lock(page)
  await button(page, "Unlock with passkey").waitFor()
  await page.waitForTimeout(1000)
  pass("the prompt never opens by itself", await field(page).isVisible())
  await picture(page, "unlock")
  const top = await button(page, "Unlock with passkey").boundingBox()
  const below = await field(page).boundingBox()
  pass("the passkey is first and the password right below", top.y < below.y && below.y - top.y < 110)
  pass(
    "both are as wide as the block, in the middle",
    top.x === below.x && top.width === below.width && top.width === 360,
    `${top.width} ${below.width}`,
  )
  await page.setViewportSize(narrow)
  await page.locator("header button[data-slot=popover-trigger]").first().click()
  await fillsPhone(page, "the workspace list")
  await page.keyboard.press("Escape")
  await page.setViewportSize(narrow)
  await page.locator("header button[data-slot=popover-trigger]").nth(1).click()
  await fillsPhone(page, "the machine list")
  await page.keyboard.press("Escape")
  await closePrompt(page, "get")
  await button(page, "Unlock with passkey").click()
  await page.waitForTimeout(2000)
  pass(
    "a prompt that was closed leaves the card",
    (await button(page, "Unlock with passkey").isEnabled()) &&
      (await page.locator("[role=alert]").getByText(/./).count()) === 0,
  )
  await button(page, "Unlock with passkey").click()
  await opened(page)
  await page.waitForTimeout(500)
  pass("the passkey opens the vault, and its use is noted", Boolean(server.passkeys[0].last_used_at))
  await lock(page)
  await field(page).fill(password)
  await field(page).press("Enter")
  await opened(page)
  pass("the password still opens it, with Enter", true)

  await visit(page, "/environment/settings")
  await button(page, "Change").click()
  await page.locator("#vault-new-password").fill(`${password} 2`)
  await page.locator("#vault-confirm-password").fill(`${password} 2`)
  await button(page, "Change password").click()
  await page.locator("#vault-new-password").waitFor({ state: "detached" })
  await lock(page)
  await button(page, "Unlock with passkey").click()
  await opened(page)
  pass("the passkey opens it after a new password", server.vault.generation === 2)

  await visit(page, "/environment/settings")
  await button(page, "Actions for Work laptop").click()
  await page.getByRole("menuitem", { name: "Rename" }).click()
  await page.locator("#passkey-name").fill("Laptop")
  await button(page, "Save").click()
  await button(page, "Actions for Laptop").waitFor()
  pass("renamed", server.passkeys[0].name === "Laptop")
  server.passkeys.push({ ...server.passkeys[0], id: "YW5vdGhlcg", name: "Security key", last_used_at: null })
  await visit(page, "/environment/settings")
  await button(page, "Actions for Security key").waitFor()
  await page.getByRole("heading", { name: "Passkeys" }).scrollIntoViewIfNeeded()
  await button(page, "Turn off").waitFor()
  await page.setViewportSize(narrow)
  const lines = await Promise.all(
    [page.getByText("Last used"), page.getByText("Never used")].map(async (line) => (await line.boundingBox()).height),
  )
  pass(
    "on a phone each passkey's description is one line, without the date",
    lines.every((height) => height < 30) &&
      !(await page
        .getByText(/^Added/)
        .first()
        .isVisible()),
    lines.join(" "),
  )
  await page.setViewportSize(wide)
  await picture(page, "list")
  await lock(page, "/environment/settings")
  await button(page, "Actions for Security key").waitFor()
  await page.getByRole("heading", { name: "Passkeys" }).scrollIntoViewIfNeeded()
  await picture(page, "locked-list")
  pass("while locked none can be added", (await button(page, "Add passkey").count()) === 0)
  await button(page, "Actions for Security key").click()
  await page.getByRole("menuitem", { name: "Remove" }).waitFor()
  pass("nor renamed", (await page.getByRole("menuitem").count()) === 1)
  await page.getByRole("menuitem", { name: "Remove" }).click()
  await button(page.getByRole("alertdialog"), "Remove").click()
  await button(page, "Actions for Security key").waitFor({ state: "detached" })
  pass("but one can be removed", server.passkeys.length === 1 && server.passkeys[0].name === "Laptop")
  await visit(page, "/environment")
  await button(page, "Unlock with passkey").click()
  await opened(page)

  // This browser's passkey answers without a value: the same passkey on an authenticator without PRF.
  const { credentials } = await cdp.send("WebAuthn.getCredentials", { authenticatorId: id })
  const plain = await open(server, { prf: false })
  await visit(plain.page, "/environment")
  await plain.cdp.send("WebAuthn.addCredential", { authenticatorId: plain.id, credential: credentials[0] })
  await button(plain.page, "Unlock with passkey").click()
  pass(
    "a passkey without a value says to enter the password",
    await shown(plain.page.getByText("This passkey can’t unlock your vault in this browser. Enter your password.")),
  )
  await picture(plain.page, "unlock-no-value")
  await plain.context.close()

  await visit(page, "/environment/settings")
  await button(page, "Actions for Laptop").click()
  await page.getByRole("menuitem", { name: "Remove" }).click()
  await picture(page, "remove")
  await button(page.getByRole("alertdialog"), "Remove").click()
  await page.getByText("No passkeys", { exact: true }).waitFor()
  await lock(page)
  await page.waitForTimeout(1500)
  pass("a removed passkey opens nothing", (await button(page, "Unlock with passkey").count()) === 0)
  pass("no secret left the browser", !server.sent.some((request) => request.includes(password)))
  await context.close()
})

await section("one passkey for the sign-in and the vault", async () => {
  const server = account()
  const own = signInAccount()
  const { context, page, cdp, id } = await open(server, { own })
  const kept = async () => (await cdp.send("WebAuthn.getCredentials", { authenticatorId: id })).credentials.length
  const proof = async () => {
    const dialog = page.getByRole("dialog").filter({ hasText: "Add passkey" })
    await dialog.getByLabel("Password", { exact: true }).fill(password)
    await dialog.getByLabel("6-digit code").fill("123456")
  }
  await setUp(page)
  await button(page, "Add passkey").click()
  await proof()
  await opened(page)
  pass(
    "the vault's setup makes one passkey for both",
    (await kept()) === 1 && server.passkeys[0]?.id === own.passkeys[0]?.id && server.passkeys[0].name === "Mac",
  )
  pass("the bell offers no other", !(await offeredInBell(page)))
  await lock(page)
  await button(page, "Unlock with passkey").click()
  await opened(page)
  pass("it opens the vault", true)
  await visit(page, "/account")
  await button(page, "Actions for Mac").click()
  await page.getByRole("menuitem", { name: "Remove" }).click()
  pass(
    "removing it says what both lose",
    await shown(page.getByText("You can no longer sign in or unlock your vault with it.")),
  )
  await button(page.getByRole("alertdialog"), "Remove").click()
  await page.getByRole("alertdialog").waitFor({ state: "detached" })
  await button(page, "Actions for Mac").waitFor({ state: "detached" })
  pass("and removes it from both", !server.passkeys.length && !own.passkeys.length)

  await cdp.send("WebAuthn.clearCredentials", { authenticatorId: id }) // as the password manager does when told
  await visit(page, "/environment/settings")
  await button(page, "Add passkey").click()
  await proof()
  const dialog = page.getByRole("dialog").filter({ has: page.locator("#passkey-password") })
  await dialog.locator("#passkey-password").fill(password)
  await button(dialog, "Continue").click()
  await button(page, "Actions for Mac").waitFor()
  pass("in Settings too", (await kept()) === 1 && server.passkeys[0].id === own.passkeys[0].id)
  const answers = server.sent.filter((request) => request.includes('"clientExtensionResults"'))
  pass(
    "the passkey's value stays in the browser",
    answers.length === 2 && answers.every((request) => request.includes('"clientExtensionResults":{}')),
  )
  await context.close()
})

await section("no PRF", async () => {
  const server = account()
  const { context, page } = await open(server, { prf: false })
  await setUp(page)
  await button(page, "Add passkey").click()
  pass(
    "a passkey without PRF is not saved and says so",
    (await shown(
      page.getByText("This passkey can’t unlock your vault. Try your device’s own passkey or a security key."),
    )) && server.passkeys.length === 0,
  )
  await picture(page, "setup-no-prf")
  await context.close()
})

await section("no WebAuthn", async () => {
  const server = account()
  const { context, page } = await open(server, { webauthn: false })
  await setUp(page)
  await opened(page)
  pass("without support setup ends after the code", !server.answered)
  pass("and the bell offers nothing", !(await offeredInBell(page)))
  await visit(page, "/environment/settings")
  pass("and Settings has no passkeys", (await page.getByText("Passkeys", { exact: true }).count()) === 0)
  server.passkeys = [
    {
      id: "YQ",
      name: "Mac",
      salt: "",
      public_key: "",
      signature: "",
      wrapped_key: "",
      transports: [],
      created_at: new Date().toISOString(),
      last_used_at: null,
    },
  ]
  await lock(page)
  await page.waitForTimeout(1500)
  pass("and the card has no passkey button", (await button(page, "Unlock with passkey").count()) === 0)
  await context.close()
})

await browser.close()
console.log(failed ? `${failed} failed` : "all passed")
process.exit(failed ? 1 : 0)
