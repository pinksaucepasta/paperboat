// G-01: open the site, sign up (new address, emailed code), land signed in on /, first-run page names Add machine.
// args {identity, loseState}. The session is a stranger's: no stored state.
import { completeSignUp, ensureInbox, verified } from "./authkit.mjs"
import { check, drive, equal, fail, see, textOf, where } from "./lib.mjs"
import { PROBLEM, main, settled, sound } from "./pages.mjs"

await drive(async (h) => {
  const identity = await ensureInbox(h.args.identity)
  const page = await h.page()
  const redirects = new Set()
  page.on("request", (request) => {
    const redirect = new URL(request.url()).searchParams.get("redirect_uri")
    if (redirect && new URL(request.url()).origin !== h.origin) redirects.add(redirect)
  })

  h.step("open the site signed out")
  const first = await page.goto(h.origin + "/")
  check(first && first.status() < 500, `GET / answered ${first?.status()}`)

  h.step("sign up with a new address and the emailed code")
  // sabotage: while the visitor is at the sign-in provider, the console loses the state it set to complete sign-in
  if (h.args.loseState) {
    await page.getByRole("link", { name: "Sign up" }).waitFor({ timeout: 90000 })
    await h.main.clearCookies({ domain: new URL(h.origin).hostname })
  }
  await completeSignUp(h.origin, page, h.args.identity, identity)
  h.step("land signed in on /")
  const account = await verified(h.origin, page, h.args.identity, identity)
  await page.waitForLoadState("domcontentloaded")
  equal(new URL(page.url()).pathname, "/", "the page after sign-up")
  equal((account.email ?? "").toLowerCase(), identity.email.toLowerCase(), "the signed-in account is the address that signed up")
  for (const redirect of redirects) equal(redirect, `${h.origin}/auth/callback`, "the sign-in redirect target")

  h.step("the first-run page names Add machine")
  await settled(page, "the first-run page")
  await see(page, main(page).getByText("Add your first machine", { exact: true }), "the first-run heading", 45000)
  const add = main(page).getByRole("button", { name: "Add machine" })
  await see(page, add, "the first-run Add machine button")
  sound(await main(page).innerText(), "the first-run page")
  await h.shot(page, "first-run")

  h.step("Add machine is not a dead end")
  await add.first().click()
  const dialog = page.getByRole("dialog")
  await see(page, dialog.getByText("Add a machine", { exact: true }), "the Add a machine dialog")
  await see(page, dialog.locator("code").filter({ hasText: /PB_TOKEN|install/i }), "the install command in the dialog", 60000)
  const dialogText = await dialog.innerText()
  if (PROBLEM.test(dialogText)) fail(`the Add machine dialog shows an error at ${where(page)}: ${await textOf(page)}`)

  h.noServerErrors("sign-up to the first-run page")
  return { email: identity.email, stored_email: identity.stored_email, account_id: identity.account_id }
})
