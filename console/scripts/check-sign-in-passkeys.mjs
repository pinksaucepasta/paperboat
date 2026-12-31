// Browser check: passkeys at the sign-in of a server with its own accounts, on its account page and after the password,
// against scripts/pages-stub.mjs with Chrome's virtual authenticator:
//   ORIGIN=http://localhost:3171 PW_MODULE=... PW_CHROMIUM=... [SHOTS=<dir>] node scripts/check-sign-in-passkeys.mjs
import {
  account,
  afterSignIn,
  button,
  checkList,
  checkOffer,
  checkSignIn,
  finish,
  open,
  password,
  section,
  servePasskeys,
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
    await it.page.waitForFunction(() => !document.querySelector('.shell-delay, [data-slot="skeleton"]'))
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
process.exit(await finish())
