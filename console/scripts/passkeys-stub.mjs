// The server's part of sign-in passkeys, and a browser with an authenticator, for the checks of the console
// (check-sign-in-passkeys.mjs, check-vault-passkeys.mjs) and of the admin panel (admin/scripts/check-passkeys.mjs). The
// signature is the server tests' matter (server/internal/passkeys); this looks at what the browser sends.
import { randomBytes } from "node:crypto"
import { mkdirSync } from "node:fs"

const { chromium } = await import(process.env.PW_MODULE ?? "playwright-core")
const shots = process.env.SHOTS
if (shots) mkdirSync(shots, { recursive: true })

export const wide = { width: 1280, height: 900 }
export const narrow = { width: 360, height: 780 }
export const password = "a long enough password"
const handle = Buffer.from("acc_lisa").toString("base64url")

let failed = 0
export const pass = (name, ok, note = "") => {
  if (!ok) failed++
  console.log(`${ok ? "PASS" : "FAIL"} ${name}${note ? ` — ${note}` : ""}`)
}
export async function section(name, run) {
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
export async function finish() {
  await browser?.close()
  console.log(failed ? `${failed} failed` : "all passed")
  return failed ? 1 : 0
}

/** A passkey nobody can use here, for a list. */
export const listed = (name, days, used) => ({
  id: Buffer.from(name).toString("base64url"),
  name,
  created_at: new Date(Date.now() - days * 86_400_000).toISOString(),
  last_used_at: used === undefined ? null : new Date(Date.now() - used * 3_600_000).toISOString(),
})

/** The account on the server. `sent`: the bodies of all requests; `open`: challenges not used yet. */
export const account = (passkeys = []) => ({ passkeys, answered: false, offers: true, sent: [], open: new Set() })

const challenge = (server) => {
  const made = randomBytes(32).toString("base64url")
  server.open.add(made)
  return made
}
const creation = (server) => ({
  rp: { id: "localhost", name: "Paperboat" },
  user: { id: handle, name: "lisa@example.test", displayName: "lisa@example.test" },
  challenge: challenge(server),
  pubKeyCredParams: [-7, -257].map((alg) => ({ type: "public-key", alg })),
  timeout: 300_000,
  excludeCredentials: server.passkeys.map(({ id }) => ({ type: "public-key", id })),
  authenticatorSelection: { residentKey: "required", requireResidentKey: true, userVerification: "required" },
  attestation: "none",
  extensions: { prf: {} },
})
/** What goes with a finished sign-in; `offer` after a password. */
export const afterSignIn = (server, offer) => ({
  user_handle: handle,
  accepted: server.passkeys.map(({ id }) => id),
  ...(offer && server.offers && !server.answered && !server.passkeys.length && { offer: creation(server) }),
})
/** Whether an answer belongs to a challenge that was asked for and is used for the first time. */
const answers = (server, credential) =>
  server.open.delete(JSON.parse(Buffer.from(credential.response.clientDataJSON, "base64url")).challenge)

/** Answers the passkey routes under `at` ("auth" or "operator"); `signedIn` makes the answer of a finished sign-in. */
export async function servePasskeys(context, server, at, signedIn) {
  const list = (route) =>
    route.fulfill({
      json: {
        data: {
          user_handle: handle,
          passkeys: server.passkeys.map(({ id, name, created_at, last_used_at }) => ({
            id,
            name,
            created_at,
            last_used_at,
          })),
          maximum: 10,
          ...(at === "operator" && { needs_password: true }),
        },
      },
    })
  const refuse = (route, status, code, message) => route.fulfill({ status, json: { error: { code, message } } })
  context.on("request", (request) => server.sent.push(`${request.url()} ${request.postData() ?? ""}`))
  await context.route(new RegExp(`/api/v1/${at}/passkey-offer/answer`), (route) => {
    server.answered = true
    return route.fulfill({ status: 204 })
  })
  await context.route(new RegExp(`/api/v1/${at}/passkeys`), (route) => {
    const request = route.request()
    const step = decodeURIComponent(new URL(request.url()).pathname.split(`/${at}/passkeys`)[1]).slice(1)
    const body = request.postDataJSON() ?? {}
    if (step === "sign-in/start")
      return route.fulfill({
        json: {
          data: { challenge: challenge(server), rpId: "localhost", userVerification: "required", timeout: 300_000 },
        },
      })
    if (step === "sign-in") {
      const used = server.passkeys.find(({ id }) => id === body.credential.id)
      const verified = Buffer.from(body.credential.response.authenticatorData, "base64url")[32] & 4
      if (!used)
        return refuse(route, 401, "passkey_unknown", "This passkey was not accepted. Use another way to sign in.")
      if (!answers(server, body.credential) || !verified)
        return refuse(route, 401, "passkey_refused", "This passkey was not accepted. Use another way to sign in.")
      used.last_used_at = new Date().toISOString()
      return route.fulfill(signedIn())
    }
    if (step === "start")
      return body.password !== password || body.code !== "123456"
        ? refuse(route, 401, "wrong_credentials", "Wrong password or code.")
        : route.fulfill({ json: { data: creation(server) } })
    const one = server.passkeys.find(({ id }) => id === step)
    if (request.method() === "POST") {
      if (!answers(server, body.credential)) return refuse(route, 401, "sign_in_expired", "This took too long.")
      server.answered = true
      server.passkeys = [...server.passkeys, { ...listed("Mac", 0), id: body.credential.id, made: body.credential }]
    } else if (request.method() === "PATCH") one.name = body.name
    else if (request.method() === "DELETE") server.passkeys = server.passkeys.filter((passkey) => passkey !== one)
    return list(route)
  })
}

/** What PAPERBOAT_SELF_HOSTED=true makes of either app: the pages of a server somebody runs themselves, not our cloud's. */
const selfHost = (context) =>
  context.route("**/runtime-config.js", (route) =>
    route.fulfill({
      contentType: "text/javascript",
      body: "window.__PB_CONFIG__={selfHosted:true};document.documentElement.dataset.selfHosted=''",
    }),
  )

let browser
/**
 * A browser of the person with an authenticator that holds `credentials`. The suggestions in the email field cannot be
 * clicked by a script, so the page's request for them waits for `pick()`, which then asks the same authenticator.
 */
export async function open({ webauthn = true, credentials = [], cookies = [], selfHosted = true, serve }) {
  browser ??= await chromium.launch({ executablePath: process.env.PW_CHROMIUM })
  const context = await browser.newContext({ viewport: wide, colorScheme: "light", reducedMotion: "reduce" })
  context.setDefaultTimeout(30_000)
  if (cookies.length) await context.addCookies(cookies)
  await context.addInitScript((webauthn) => {
    if (!webauthn) return void delete window.PublicKeyCredential
    if (typeof PublicKeyCredential === "undefined") return
    window.asked = []
    window.signalled = []
    PublicKeyCredential.isConditionalMediationAvailable = async () => true
    PublicKeyCredential.signalAllAcceptedCredentials = async (told) => void window.signalled.push(told)
    PublicKeyCredential.signalUnknownCredential = async (told) => void window.signalled.push(told)
    const get = navigator.credentials.get.bind(navigator.credentials)
    navigator.credentials.get = ({ mediation, signal, publicKey }) => {
      window.asked.push(mediation ?? "prompt")
      if (mediation !== "conditional") return get({ publicKey })
      return new Promise((resolve, reject) => {
        window.pick = () => get({ publicKey }).then(resolve, reject)
        signal.addEventListener("abort", () => reject(signal.reason))
      })
    }
  }, webauthn)
  if (selfHosted) await selfHost(context)
  await serve(context)
  const page = await context.newPage()
  page.on("pageerror", (error) => pass("no page error", false, error.message.slice(0, 200)))
  page.on("console", (said) => {
    // The sidebar's own script hides Billing before React starts (components/navigation.tsx), which a development build reports.
    const known = /^Failed to load resource|^A tree hydrated[^]*<NavigationGroups/
    if (said.type() === "error" && !known.test(said.text()))
      pass("no console error", false, `${page.url()} ${said.text().slice(0, 1500)}`)
  })
  const cdp = await context.newCDPSession(page)
  await cdp.send("WebAuthn.enable")
  const { authenticatorId } = await cdp.send("WebAuthn.addVirtualAuthenticator", {
    options: {
      protocol: "ctap2",
      ctap2Version: "ctap2_1",
      transport: "internal",
      hasResidentKey: true,
      hasUserVerification: true,
      isUserVerified: true,
      automaticPresenceSimulation: true,
      hasPrf: true,
    },
  })
  for (const credential of credentials) await cdp.send("WebAuthn.addCredential", { authenticatorId, credential })
  const kept = async () => (await cdp.send("WebAuthn.getCredentials", { authenticatorId })).credentials
  return { context, page, kept }
}

/** The four pictures of what is on the page now, without reloading it; `at`: what to scroll to. */
export async function picture(page, name, at) {
  if (!shots) return
  for (const scheme of ["light", "dark"])
    for (const viewport of [wide, narrow]) {
      await page.emulateMedia({ colorScheme: scheme, reducedMotion: "reduce" })
      await page.setViewportSize(viewport)
      await at?.evaluate((element) => element.scrollIntoView({ block: "center" }))
      await page.addStyleTag({ content: "nextjs-portal { display: none }" }) // the development build's badge
      await page.waitForTimeout(300)
      await page.screenshot({ path: `${shots}/${name}-${scheme}-${viewport.width}.png` })
    }
  await page.emulateMedia({ colorScheme: "light", reducedMotion: "reduce" })
  await page.setViewportSize(wide)
}
export const button = (at, name) => at.getByRole("button", { name, exact: true })
export const shown = (locator) =>
  locator
    .first()
    .waitFor({ timeout: 15_000 })
    .then(
      () => true,
      () => false,
    )
/** The next prompt of `kind` ("create" or "get") is closed by the person: what every browser then answers. */
export const closePrompt = (page, kind) =>
  page.evaluate((kind) => {
    const real = navigator.credentials[kind]
    navigator.credentials[kind] = (options) => {
      if (options.mediation === "conditional") return real.call(navigator.credentials, options)
      navigator.credentials[kind] = real
      return Promise.reject(new DOMException("The operation either timed out or was not allowed.", "NotAllowedError"))
    }
  }, kind)

/** The section "Passkeys" and its dialogs, the same in both apps. `visit` opens the page it is on. */
export async function checkList({ page, kept, server, visit, name }) {
  const heading = page.getByRole("heading", { name: "Passkeys", exact: true })
  const at = async () => {
    await visit()
    await heading.scrollIntoViewIfNeeded()
  }
  await at()
  await page.getByText("No passkeys", { exact: true }).waitFor()
  await picture(page, `${name}-list-0`, heading)

  await button(page, "Add passkey").click()
  const dialog = page.getByRole("dialog").filter({ hasText: "Add passkey" })
  await dialog.getByLabel("Password", { exact: true }).fill("wrong")
  await picture(page, `${name}-add`)
  await dialog.getByLabel("6-digit code").fill("123456")
  pass(`${name}: a wrong password is refused`, await shown(dialog.getByRole("alert")))
  pass(`${name}: before the browser asks`, (await kept()).length === 0)
  await picture(page, `${name}-add-refused`)
  await dialog.getByLabel("Password", { exact: true }).fill(password)
  await closePrompt(page, "create")
  await dialog.getByLabel("6-digit code").fill("123456")
  await dialog.getByText("Your browser asks for").waitFor()
  await button(dialog, "Continue").waitFor()
  pass(`${name}: a closed prompt is not an error`, (await dialog.getByRole("alert").count()) === 0)
  await picture(page, `${name}-add-again`)
  await button(dialog, "Continue").click()
  await button(page, "Actions for Mac").waitFor()
  pass(`${name}: and asks for no second proof`, server.passkeys.length === 1)
  pass(
    `${name}: what an extension answers stays in the browser`,
    JSON.stringify(server.passkeys[0].made).includes('"clientExtensionResults":{}'),
  )
  pass(
    `${name}: the password manager hears which ones work`,
    (await page.evaluate(() => window.signalled.at(-1)))?.allAcceptedCredentialIds[0] === server.passkeys[0].id,
  )
  await page.waitForTimeout(500)
  await picture(page, `${name}-list-1`, heading)

  const mine = server.passkeys[0]
  server.passkeys = [listed("iCloud Keychain", 40, 3), mine, listed("Security key", 90)]
  await at()
  await button(page, "Actions for Security key").waitFor()
  await picture(page, `${name}-list-3`, heading)
  await button(page, "Actions for Security key").click()
  await page.getByRole("menuitem", { name: "Rename" }).waitFor()
  await picture(page, `${name}-menu`)
  await page.getByRole("menuitem", { name: "Rename" }).click()
  await page.getByRole("dialog").getByLabel("Name").fill("Spare key")
  await picture(page, `${name}-rename`)
  await button(page, "Save").click()
  await button(page, "Actions for Spare key").waitFor()
  pass(`${name}: renamed`, server.passkeys[2].name === "Spare key")
  await button(page, "Actions for Spare key").click()
  await page.getByRole("menuitem", { name: "Remove" }).click()
  await page.getByRole("alertdialog").waitFor()
  await picture(page, `${name}-remove`)
  await button(page.getByRole("alertdialog"), "Remove").click()
  await page.getByRole("alertdialog").waitFor({ state: "detached" })
  await button(page, "Actions for Spare key").waitFor({ state: "detached" })
  pass(`${name}: removed`, server.passkeys.length === 2)
  pass(
    `${name}: the password manager hears of it`,
    (await page.evaluate(() => window.signalled.at(-1))).allAcceptedCredentialIds.length === 2,
  )
  return mine
}

/** The sign-in page: suggestions, the button, a closed prompt, a refusal. `login` opens it signed out, `inside` waits for the app. */
export async function checkSignIn({ start, server, name, login, inside, credentials }) {
  const one = async (run) => {
    const it = await start({ credentials })
    await login(it.page)
    await button(it.page, "Sign in with a passkey").waitFor()
    await run(it.page)
    await it.context.close()
  }
  const suggested = (page) => page.waitForFunction(() => window.asked.includes("conditional") && window.pick)
  await one(async (page) => {
    await suggested(page)
    pass(
      `${name}: the email field takes passkeys`,
      (await page.getByLabel("Email").getAttribute("autocomplete")) === "username webauthn",
    )
    await picture(page, `${name}-sign-in`)
    await page.evaluate(() => window.pick())
    await inside(page)
    pass(`${name}: a suggested passkey signs in`, true)
  })
  await one(async (page) => {
    await suggested(page)
    await closePrompt(page, "get")
    await button(page, "Sign in with a passkey").click()
    await page.waitForFunction(() => window.asked.filter((how) => how === "conditional").length === 2)
    pass(
      `${name}: a closed prompt is not an error, and suggestions come back`,
      (await page.getByRole("alert").filter({ hasText: /./ }).count()) === 0,
    )
    await button(page, "Sign in with a passkey").click()
    await inside(page)
    pass(`${name}: the button signs in`, true)
  })
  const kept = server.passkeys
  await one(async (page) => {
    await suggested(page)
    server.passkeys = []
    await button(page, "Sign in with a passkey").click()
    pass(`${name}: a removed passkey is refused`, await shown(page.getByText(/This passkey was/)))
    const forgotten = await page.evaluate(() => window.signalled.map((told) => told.credentialId))
    pass(`${name}: the password manager hears that it is gone`, forgotten.join() === kept[0].id)
    await picture(page, `${name}-sign-in-refused`)
  })
  server.passkeys = kept
  const without = await start({ webauthn: false })
  await login(without.page)
  await button(without.page, "Sign in").waitFor()
  pass(
    `${name}: no button where passkeys cannot work`,
    (await button(without.page, "Sign in with a passkey").count()) === 0,
  )
  await without.context.close()
}

/** The offer after a password: "Not now" ends it, "Add passkey" makes one. `signIn` goes through the password. */
export async function checkOffer({ start, fresh, name, signIn, inside }) {
  let server = fresh()
  const first = await start({})
  await signIn(first.page)
  await button(first.page, "Not now").waitFor()
  await picture(first.page, `${name}-offer`)
  await closePrompt(first.page, "create")
  await button(first.page, "Add passkey").click()
  await first.page.waitForTimeout(500)
  pass(
    `${name}: a closed prompt leaves the offer`,
    (await button(first.page, "Not now").isEnabled()) && !server.answered,
  )
  await button(first.page, "Not now").click()
  await inside(first.page)
  pass(`${name}: Not now is kept on the server`, server.answered)
  await first.context.close()
  const again = await start({})
  await signIn(again.page)
  await inside(again.page)
  pass(`${name}: and nobody is asked again`, true)
  await again.context.close()

  server = fresh()
  const adds = await start({})
  await signIn(adds.page)
  await button(adds.page, "Add passkey").click()
  await inside(adds.page)
  pass(`${name}: the offer adds a passkey`, server.passkeys.length === 1)
  await adds.context.close()
}
