// Browser check: passkeys at the sign-in of a server with its own accounts, on its account page and after the password,
// against tools/pages-stub.mjs with Chrome's virtual authenticator:
//   ORIGIN=http://localhost:3171 PW_MODULE=... PW_CHROMIUM=... [SHOTS=<dir>] node tools/check-sign-in-passkeys.mjs
import {
  account,
  afterSignIn,
  button,
  checkList,
  checkOffer,
  checkSignIn,
  finish,
  listed,
  open,
  pass,
  password,
  picture,
  section,
  servePasskeys,
  shown,
} from "./passkeys-stub.mjs"

const origin = process.env.ORIGIN ?? "http://localhost:3171"
const own = { name: "pb-stub", value: "selfhost", url: origin }
const session = [
  { name: "pb-dev-session", value: "rows", url: origin },
  { name: "pb-workspace", value: "personal", url: origin },
]
let server = account()

/** A browser of the account; signing in gives it its session. */
const start = (options, cookies = [own]) =>
  open({
    ...options,
    cookies,
    serve: async (context) => {
      const signedIn = (offer) => ({
        json: { data: { state: "signed_in", passkeys: afterSignIn(server, offer) } },
        headers: { "set-cookie": "pb-dev-session=rows; Path=/" },
      })
      await servePasskeys(context, server, "auth", () => signedIn(false))
      await context.route(/\/api\/v1\/auth\/password\/sign-in/, (route) => route.fulfill(signedIn(true)))
    },
  })
const login = (page) => page.goto(`${origin}/login`, { timeout: 90_000 })
const inside = (page) => page.waitForURL(`${origin}/`, { timeout: 60_000, waitUntil: "commit" })

let credentials = []
await section("the account page", async () => {
  const it = await start({}, [own, ...session])
  const visit = async () => {
    await it.page.goto(`${origin}/account`, { timeout: 90_000 })
    await it.page.waitForFunction(() => !document.querySelector(".shell-delay"))
  }
  server.passkeys = [await checkList({ ...it, server, visit, name: "console" })]
  credentials = await it.kept()
  await it.context.close()
})
await section("the sign-in page", () => checkSignIn({ start, server, name: "console", login, inside, credentials }))
await section("the offer", () =>
  checkOffer({
    start,
    fresh: () => (server = account()),
    name: "console",
    inside,
    signIn: async (page) => {
      await login(page)
      await page.getByLabel("Email").fill("lisa@example.test")
      await page.getByLabel("Password", { exact: true }).fill(password)
      await button(page, "Sign in").click()
    },
  }),
)
await section("connecting a provider", async () => {
  for (const has of [true, false]) {
    const it = await start({}, [own, ...session])
    const sent = []
    await it.context.route(/\/api\/v1\/auth\/options/, (route) =>
      route.fulfill({
        json: {
          data: {
            password: true,
            passkeys: true,
            registrations: "everyone",
            mail: false,
            providers: [{ provider_id: "company", name: "Company" }],
          },
        },
      }),
    )
    const second_factor = { on: has, required: false, recovery_codes_left: has ? 10 : 0 }
    await it.context.route(/\/api\/v1\/auth\/methods/, (route) =>
      route.fulfill({ json: { data: { password: has, second_factor, providers: [] } } }),
    )
    await it.context.route(/\/api\/v1\/auth\/providers\/company\/start/, (route) => {
      sent.push(route.request().postDataJSON())
      return route.fulfill({
        status: 401,
        json: has
          ? { error: { code: "wrong_code", message: "Wrong code." } }
          : { error: { code: "reauthentication_required", message: "Sign in again first." } },
      })
    })
    await it.page.goto(`${origin}/account`, { timeout: 90_000 })
    await it.page.waitForFunction(() => !document.querySelector(".shell-delay"))
    await it.page.getByText("Company", { exact: true }).waitFor() // not what the server drew, which takes no click yet
    // Storage says "Connect" too while its bucket is still loading, and takes no click then.
    await it.page.locator("button:not([inert] *)", { hasText: /^Connect$/ }).click()
    const dialog = it.page.getByRole("dialog")
    if (has) {
      await dialog.getByLabel("Password").fill(password)
      await picture(it.page, "console-connect")
      await dialog.getByLabel("6-digit code").fill("123456") // the sixth digit sends the form
      pass("connecting a provider: a wrong code is said", await shown(dialog.getByText("Wrong code.")))
      const { purpose, password: typed, code } = sent[0]
      pass("connecting a provider sends the proof", purpose === "connect" && typed === password && code === "123456")
    } else {
      await button(dialog, "Continue").click()
      await button(dialog, "Sign in").waitFor()
      await picture(it.page, "console-connect-again")
      const left = it.page.waitForRequest((request) => request.url().includes("reauth=1&return_to=%2Faccount"))
      await button(dialog, "Sign in").click()
      await left
      pass("without a password and an authenticator it asks for a new sign-in", true)
    }
    await it.context.close()
  }
})
await section("setting up an authenticator", async () => {
  const it = await start({}, [own, ...session])
  const sent = []
  const second_factor = { on: false, required: false, recovery_codes_left: 0 }
  await it.context.route(/\/api\/v1\/auth\/methods/, (route) =>
    route.fulfill({ json: { data: { password: true, second_factor, providers: [] } } }),
  )
  await it.context.route(/\/api\/v1\/auth\/second-factor\/setup$/, (route) => {
    sent.push(route.request().postDataJSON())
    const secret = "JBSWY3DPEHPK3PXP"
    return route.fulfill({ json: { data: { secret, otpauth_url: `otpauth://totp/Paperboat:lisa?secret=${secret}` } } })
  })
  await it.page.goto(`${origin}/account`, { timeout: 90_000 })
  await it.page.waitForFunction(() => !document.querySelector(".shell-delay"))
  await button(it.page, "Set up").click()
  const dialog = it.page.getByRole("dialog")
  await dialog.getByLabel("Password").fill(password)
  await picture(it.page, "console-set-up")
  await button(dialog, "Continue").click()
  pass("setting up an authenticator: the key comes after the password", await shown(dialog.getByLabel("6-digit code")))
  pass("setting up an authenticator asks once", sent.length === 1 && sent[0].password === password)
  await it.context.close()
})
await section("our own cloud, where WorkOS does the sign-in", async () => {
  server = account([listed("Mac", 9)])
  const { context, page } = await start({ selfHosted: false }, session)
  // Its server has no such address (server/internal/httpapi/own_accounts_handlers.go).
  await context.route(/\/api\/v1\/auth\/options/, (route) =>
    route.fulfill({ status: 404, json: { error: { code: "not_found", message: "Not found." } } }),
  )
  await page.goto(`${origin}/account`, { timeout: 90_000 })
  await page.getByRole("heading", { name: "Where you’re signed in" }).waitFor()
  await page.waitForTimeout(2000)
  pass("cloud: Account has no passkeys", (await page.getByText("Passkeys", { exact: true }).count()) === 0)
  await picture(page, "cloud-account")
  await page.goto(`${origin}/`, { timeout: 90_000 })
  await page.getByRole("link", { name: "Machines" }).first().waitFor()
  await page.waitForTimeout(2000)
  pass("cloud: nothing is offered after the sign-in", (await page.getByText(/passkey/i).count()) === 0)
  const to = await context.request.get(`${origin}/auth/sign-in`, { maxRedirects: 0 })
  pass(
    "cloud: the sign-in is not this server's own page",
    !new URL(to.headers().location, origin).pathname.startsWith("/login"),
  )
  await context.clearCookies()
  await login(page)
  await page.waitForTimeout(3000)
  pass("cloud: and that page has no passkey button", (await button(page, "Sign in with a passkey").count()) === 0)
  pass("cloud: nobody asked the server about passkeys", !server.sent.some((request) => /auth\/passkey/.test(request)))
  await context.close()
})
await section("a new password through a link", async () => {
  for (const [what, has, state] of [
    ["", true, "signed_in"],
    [", also after a required set-up of the authenticator", true, "second_factor_setup"],
    ["", false, "signed_in"],
  ]) {
    server = account(has ? [listed("Mac", 9)] : [])
    server.answered = true
    const it = await start({})
    const headers = { "set-cookie": "pb-dev-session=rows; Path=/" }
    const passkeys = afterSignIn(server, false)
    // Answered here, like every write of this check: the console takes writes only at its own address, not at this name.
    const link = { kind: "reset", email: "lisa@example.test", needs_name: false, needs_password: true }
    await it.context.route(/\/api\/v1\/auth\/links\/inspect/, (route) =>
      route.fulfill({ json: { data: { ...link, expires_at: new Date(Date.now() + 3_600_000).toISOString() } } }),
    )
    const setup = { secret: "JBSWY3DPEHPK3PXP", otpauth_url: "otpauth://totp/Paperboat:lisa?secret=JBSWY3DPEHPK3PXP" }
    await it.context.route(/\/api\/v1\/auth\/second-factor\/setup$/, (route) =>
      route.fulfill({ json: { data: setup } }),
    )
    await it.context.route(/\/api\/v1\/auth\/links\/use/, (route) =>
      route.fulfill({ json: { data: { state, ...(state === "signed_in" && { passkeys }) } }, headers }),
    )
    await it.context.route(/\/api\/v1\/auth\/second-factor\/setup\/confirm/, (route) =>
      route.fulfill({ json: { data: { recovery_codes: ["k4d92-mfxq7"], passkeys } }, headers }),
    )
    await it.page.goto(`${origin}/link#token=reset`, { timeout: 90_000 })
    await it.page.getByLabel("Password", { exact: true }).fill(password)
    await button(it.page, "Set password").click()
    if (state !== "signed_in") {
      await it.page.getByLabel("6-digit code").fill("123456")
      await button(it.page, "I saved them").click()
    }
    if (has) {
      pass(
        `console: a new password names the passkeys that stay${what}`,
        await shown(it.page.getByText("Your passkeys still sign you in.")),
      )
      if (!what) await picture(it.page, "console-new-password")
      await button(it.page, "Continue").click()
    }
    await inside(it.page)
    pass(`console: and opens the console ${has ? "after it" : "at once without any"}${what}`, true)
    await it.context.close()
  }
})
process.exit(await finish())
