// G-03: the /cli/authorize page of a `pb login` link, approved as the session's account. args {url, email}.
import { check, drive, equal, fail, see, textOf, where } from "./lib.mjs"

const letters = (text) => (text ?? "").replace(/[^A-Za-z0-9]/g, "").toUpperCase()

await drive(async (h) => {
  const page = await h.page()
  const url = new URL(h.args.url)
  equal(url.pathname, "/cli/authorize", "the approval link's page")
  h.step("the approval page names the account and shows the terminal's code")
  const response = await page.goto(h.args.url)
  check(!response || response.status() < 400, `the approval link answered HTTP ${response?.status()}`)
  const approve = page.getByRole("button", { name: /^(Sign in|Add)$/ })
  await approve.waitFor({ timeout: 60000 }).catch(async () => fail(`no Add/Sign in button at ${where(page)}: ${await textOf(page)}`))
  await see(page, page.getByText(/^(Add this computer to Paperboat\?|Sign in again\?)$/), "the approval title")
  const body = await page.locator("body").innerText()
  check(body.toLowerCase().includes(h.args.email.toLowerCase()), `the approval page does not name the signed-in account: ${await textOf(page, 400)}`)
  await see(page, page.getByText("Approve only if this matches the code in your terminal."), "the code warning")
  const shown = await page.locator("p.font-mono").first().innerText({ timeout: 10000 }).catch(() => "")
  const expected = url.searchParams.get("code")
  check(letters(shown).length >= 6, "the approval page shows no code")
  if (expected) equal(letters(shown), letters(expected), "the code on the page against the code in the terminal's link")
  await see(page, page.getByRole("button", { name: "Deny" }), "the Deny button")
  await h.shot(page, "approval-request")

  h.step("approve")
  await approve.click()
  await see(page, page.getByText(/^(Added to .+|Signed in)$/), "the approval success title", 60000)
  const after = await page.locator("body").innerText()
  h.noServerErrors("approving the CLI sign-in")
  return { code_letters: letters(shown).length, names_account_after: after.toLowerCase().includes(h.args.email.toLowerCase()) }
})
