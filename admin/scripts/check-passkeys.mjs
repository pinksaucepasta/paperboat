// Browser check: passkeys at the admin panel's sign-in, under "My sign-in" and after the password, with Chrome's virtual
// authenticator, against scripts/fixture.mts. It runs the BUILT app (`bun run build` first) at a name: no passkey belongs to
// an address, which check-admin.mjs uses.
//   PW_MODULE=... PW_CHROMIUM=... [SHOTS=<dir>] node scripts/check-passkeys.mjs
import { spawn } from "node:child_process"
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
} from "../../console/scripts/passkeys-stub.mjs"
import { startFixture } from "./fixture.mts"

const origin = "http://localhost:3197"
const fixture = await startFixture(3196)
const app = spawn("node", ["node_modules/next/dist/bin/next", "start", "-p", "3197"], {
  env: {
    ...process.env,
    ADMIN_ORIGIN: origin,
    ADMIN_PAPERBOAT_SERVER_URL: "http://127.0.0.1:3196",
    STATUS_API_URL: "http://127.0.0.1:3196",
    STATUS_ADMIN_TOKEN: "fixture",
    NEXT_TELEMETRY_DISABLED: "1",
  },
  stdio: ["ignore", "inherit", "inherit"],
})
for (let tries = 0; tries < 100 && !(await fetch(`${origin}/login`).catch(() => undefined)); tries++)
  await new Promise((resolve) => setTimeout(resolve, 200))

const login = (page) => page.goto(`${origin}/login`)
const inside = (page) => page.waitForURL(`${origin}/`, { waitUntil: "commit" })

/** Both panels have passkeys: a self-hosted server's and our own cloud's, whose operators are no accounts. */
for (const selfHosted of [true, false]) {
  const name = selfHosted ? "admin" : "admin-cloud"
  const cookie = (who) => ({
    name: "pb-operator-session",
    value: selfHosted ? `${who}-selfhost` : who,
    url: origin,
  })
  const session = [cookie("admin"), { name: "pb-admin-csrf", value: "csrf-fixture", url: origin }]
  let server = account()
  const start = (options, cookies = [cookie("nobody")]) =>
    open({
      ...options,
      cookies,
      selfHosted,
      serve: async (context) => {
        const signedIn = (offer) => ({
          json: { data: { mfa: "verified", passkeys: afterSignIn(server, offer) } },
          headers: { "set-cookie": `pb-operator-session=${cookie("admin").value}; Path=/` },
        })
        await servePasskeys(context, server, "operator", () => signedIn(false))
        await context.route(/\/api\/v1\/operator\/login/, (route) =>
          route.fulfill({ json: { data: { mfa: "verify" } } }),
        )
        await context.route(/\/api\/v1\/operator\/mfa\/verify/, (route) => route.fulfill(signedIn(true)))
      },
    })
  let credentials = []
  await section(`${name}: My sign-in`, async () => {
    const it = await start({}, session)
    const visit = async () => {
      await it.page.goto(`${origin}/settings?tab=me`)
      await it.page.waitForFunction(
        () => !document.querySelector('[data-state="loading"], main [data-slot="skeleton"]'),
      )
    }
    server.passkeys = [await checkList({ ...it, server, visit, name })]
    credentials = await it.kept()
    await it.context.close()
  })
  await section(`${name}: the sign-in page`, () => checkSignIn({ start, server, name, login, inside, credentials }))
  await section(`${name}: the offer`, () =>
    checkOffer({
      start,
      fresh: () => (server = account()),
      name,
      inside,
      signIn: async (page) => {
        await login(page)
        await page.getByLabel("Email").fill("op@example.test")
        await page.getByLabel("Password", { exact: true }).fill(password)
        await button(page, "Sign in").click()
        await page.getByLabel("6-digit code").fill("123456")
      },
    }),
  )
}
app.kill()
fixture.close()
process.exit(await finish())
