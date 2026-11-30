// Fixture: approve a `pb login` / `pb setup` link as the session's account. args {url}.
import { drive, fail, see, textOf, where } from "./lib.mjs"

await drive(async (h) => {
  const page = await h.page()
  h.step("open the approval link")
  const response = await page.goto(h.args.url)
  const button = page.getByRole("button", { name: /^(Sign in|Add)$/ })
  await button.waitFor({ timeout: 60000 }).catch(async () => fail(`no Sign in/Add button at ${where(page)} (HTTP ${response?.status() ?? "none"}): ${await textOf(page)}`))
  await h.shot(page, "approval-request")
  h.step("approve")
  await button.click()
  await see(page, page.getByText(/^(Added to .+|Signed in)$/), "the approval success title", 60000)
  h.noServerErrors("approving the CLI sign-in")
  return { page_text: await textOf(page, 400) }
})
