// G-27: the status page, the docs and a support link are reachable from the signed-in console.
import { check, drive, fail, see } from "./lib.mjs"

const WANTED = { status: /^(system )?status$/i, docs: /^(docs|documentation)$/i, support: /(support|contact|get help|^help$)/i }

await drive(async (h) => {
  const page = await h.page()
  h.step("open the console")
  await page.goto(`${h.origin}/`)
  await see(page, page.getByRole("navigation").or(page.locator("main")), "the signed-in console", 60000)
  const found = {}
  // One snapshot of every link, read inside the page in one go: the console re-renders while it polls (machines table,
  // bandwidth period), and a per-element read of a link that was replaced meanwhile waits the full 30 s for it. A link
  // is judged by its aria-label, else its text, exactly as before; a snapshot never sees a half-replaced list twice.
  const collect = async () => {
    const links = await page.$$eval("a[href]", (anchors) =>
      anchors.map((anchor) => ({ label: (anchor.getAttribute("aria-label") || anchor.innerText || "").trim(), href: anchor.getAttribute("href") })))
    for (const { label, href } of links) {
      for (const [key, pattern] of Object.entries(WANTED)) if (!found[key] && pattern.test(label)) found[key] = { label, href }
    }
  }
  await collect()
  h.step("look in the menus")
  const triggers = page.locator('[aria-haspopup="menu"]')
  const count = await triggers.count()
  for (let index = 0; index < count && Object.keys(found).length < 3; index++) {
    if (!(await triggers.nth(index).isVisible())) continue
    await triggers.nth(index).click()
    await page.getByRole("menu").first().waitFor({ timeout: 5000 }).catch(() => {})
    await collect()
    await h.shot(page, `menu-${index}`)
    await page.keyboard.press("Escape")
  }
  const missing = Object.keys(WANTED).filter((key) => !found[key])
  check(missing.length === 0, `no ${missing.join(" or ")} link anywhere in the console (pages and menus); found: ${Object.keys(found).join(", ") || "none"}`)
  h.step("every link answers")
  const checked = {}
  for (const [key, { href }] of Object.entries(found)) {
    if (href.startsWith("mailto:")) {
      checked[key] = "mailto"
      continue
    }
    const target = new URL(href, h.origin).toString()
    const response = await page.request.get(target, { timeout: 45000 }).catch((error) => fail(`${key} link ${new URL(target).host} did not answer: ${error.message}`))
    check(response.status() === 200, `${key} link ${new URL(target).host}${new URL(target).pathname} answered ${response.status()}`)
    checked[key] = `${new URL(target).host}${new URL(target).pathname}`
  }
  return { links: checked }
})
