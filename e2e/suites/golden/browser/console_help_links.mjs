// G-27: the status page answers from the signed-in console; Docs and Support are links in the account menu at the foot of the
// sidebar that point at the configured targets. Docs and Support are only read, never fetched: the docs site may not be live and a mailto has
// nothing to fetch.
import { check, drive, fail, see } from "./lib.mjs"
import { STATUS, judgeHelp } from "./helplinks.mjs"

const HELP_LINKS = '[role="menu"] a[href]'

await drive(async (h) => {
  const page = await h.page()
  const wantedDocs = h.args.docsUrl
  const wantedSupport = h.args.supportMailto
  if (!wantedDocs || !wantedSupport) fail("the harness passed no docs URL or support address to check")
  h.step("open the console")
  await page.goto(`${h.origin}/`)
  await see(page, page.getByRole("navigation").or(page.locator("main")), "the signed-in console", 60000)
  // One snapshot of the links, read inside the page in one go: the console re-renders while it polls (machines table,
  // bandwidth period), and a per-element read of a link that was replaced meanwhile waits the full 30 s for it.
  const snapshot = (selector) =>
    page.$$eval(selector, (anchors) =>
      anchors.map((anchor) => ({ label: (anchor.getAttribute("aria-label") || anchor.innerText || "").trim(), href: anchor.getAttribute("href") })))

  h.step("Docs and Support are in the account menu with the configured targets")
  await page.locator('[data-slot="sidebar-footer"] button').first().click()
  await page.getByRole("menu").first().waitFor({ timeout: 5000 }).catch(() => {})
  const help = await snapshot(HELP_LINKS)
  const seen = help.map(({ label, href }) => `${label || "(no label)"} -> ${href}`).join("; ")
  const { docs, support, problems } = judgeHelp(help, wantedDocs, wantedSupport)
  await h.shot(page, "help-menu")
  await page.keyboard.press("Escape")
  check(problems.length === 0, `${problems.join("; ")}; help links: ${seen || "none"}`)

  h.step("the status link answers")
  const status = help.find(({ label }) => STATUS.test(label))
  check(status, "no Status link in the Help menu")
  const target = new URL(status.href, h.origin).toString()
  const response = await page.request.get(target, { timeout: 45000 }).catch((error) => fail(`status link ${new URL(target).host} did not answer: ${error.message}`))
  check(response.status() === 200, `status link ${new URL(target).host}${new URL(target).pathname} answered ${response.status()}`)
  return { links: { status: `${new URL(target).host}${new URL(target).pathname}`, docs: docs.href, support: support.href } }
})
