// G-02: sign out, sign in again, expire the session, return to a deep page. args {identity, breakReturn}.
// The session starts signed in as the account.
import { readIdentity, signIn, me } from "./authkit.mjs"
import { check, drive, equal, fail, see, textOf, until, where } from "./lib.mjs"
import { atSignIn, main, open, sessionCookies, settled, sound } from "./pages.mjs"

// A page deeper than the menu, with its tab in the query: both parts must survive signing in.
const DEEP = "/access?tab=tokens"
const at = (page) => { const url = new URL(page.url()); return url.pathname + url.search }
const deepProof = (page) => main(page).getByRole("link", { name: "Create token" })

await drive(async (h) => {
  const identity = readIdentity(h.args.identity)
  const page = await h.page()
  const context = h.main
  // every document navigation, to see a redirect loop
  const navigations = []
  page.on("request", (request) => {
    if (request.isNavigationRequest() && request.frame() === page.mainFrame()) navigations.push(new URL(request.url()).pathname)
  })
  const notALoop = (since, what) => {
    const counted = navigations.slice(since).filter((path) => path === "/auth/sign-in").length
    check(counted <= 3, `${what}: /auth/sign-in was requested ${counted} times, a redirect loop`)
  }
  const signedOutAt = async (what) => {
    await until(() => atSignIn(h, page), 60000, `${what}: a sign-in page with an address field`).catch(async (error) => fail(`${error.message}; at ${where(page)}: ${await textOf(page)}`))
  }
  const backOnDeepPage = async (what) => {
    await until(() => new URL(page.url()).origin === h.origin && at(page) === DEEP, 60000, `${what}: back on ${DEEP}`).catch(async (error) => fail(`${error.message}; now at ${where(page)}: ${await textOf(page)}`))
    await settled(page, what)
    await see(page, deepProof(page), `${what}: the page's content`)
    sound(await main(page).innerText(), what)
  }

  h.step("signed in")
  await open(h, page, "/", { what: "home before sign-out" })
  equal((await me(h.origin, page)).status, 200, "GET /api/v1/me while signed in")
  const saved = await sessionCookies(context, h.origin)
  check(saved.length > 0, "no console session cookie while signed in")

  h.step("sign out")
  await page.locator('[data-slot="sidebar-footer"] button').first().click()
  await page.getByRole("menuitem", { name: "Sign out" }).click()
  await until(async () => (await me(h.origin, page)).status === 401, 90000, "/api/v1/me answers 401 after sign-out", 2000)
  const replay = await h.playwright.request.newContext({ storageState: { cookies: saved, origins: [] } })
  const replayed = (await replay.get(h.origin + "/api/v1/me", { failOnStatusCode: false })).status()
  await replay.dispose()
  equal(replayed, 401, "the saved session cookie replayed after sign-out")

  h.step("a deep page while signed out asks to sign in")
  await page.waitForTimeout(3000) // the sign-out round trip through the provider settles
  let since = navigations.length
  await page.goto(h.origin + DEEP, { waitUntil: "domcontentloaded" }).catch(() => {})
  await signedOutAt("the deep page while signed out")
  notALoop(since, "the deep page while signed out")
  // sabotage: the console loses the page to return to while the visitor is signing in
  if (h.args.breakReturn) await context.clearCookies({ name: "pb-return" })

  h.step("sign in again returns to the same deep page")
  await signIn(h.origin, page, identity)
  await backOnDeepPage("after signing in again")
  equal((await me(h.origin, page)).status, 200, "GET /api/v1/me after signing in again")

  h.step("an expired session (cookie cleared) on a deep link")
  await context.clearCookies({ name: /^(__Host-pb-session|pb-dev-session)$/ })
  equal((await me(h.origin, page)).status, 401, "GET /api/v1/me with the session cookie gone")
  since = navigations.length
  await page.goto(h.origin + DEEP, { waitUntil: "domcontentloaded" }).catch(() => {})
  await until(async () => (await atSignIn(h, page)) || (await me(h.origin, page)).status === 200, 60000, "re-authentication starts for the expired session")
  if ((await me(h.origin, page)).status !== 200) await signIn(h.origin, page, identity)
  await backOnDeepPage("after the expired session on a deep link")
  notALoop(since, "re-authentication on a deep link")

  h.step("an expired session while the page is open")
  await open(h, page, "/", { what: "home before the in-app expiry" })
  await context.clearCookies({ name: /^(__Host-pb-session|pb-dev-session)$/ })
  since = navigations.length
  await page.locator(`a[href="/usage"]:visible`).first().click({ timeout: 20000 })
  await until(async () => (await atSignIn(h, page)) || (new URL(page.url()).pathname === "/usage" && (await me(h.origin, page)).status === 200), 90000, "the open page re-authenticates after its session expired").catch(async (error) => fail(`${error.message}; at ${where(page)}: ${await textOf(page)}`))
  if ((await me(h.origin, page)).status !== 200) await signIn(h.origin, page, identity)
  await until(() => new URL(page.url()).origin === h.origin && new URL(page.url()).pathname === "/usage", 60000, "back on /usage, the page that was being opened").catch(async (error) => fail(`${error.message}; now at ${where(page)}: ${await textOf(page)}`))
  await settled(page, "/usage after re-authentication")
  sound(await main(page).innerText(), "/usage after re-authentication")
  notALoop(since, "re-authentication of an open page")

  h.noServerErrors("signing out, signing in and expiring")
  return { ok: true }
})
