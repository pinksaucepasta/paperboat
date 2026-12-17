// G-24: Free -> Pro through Stripe's TEST-MODE Checkout with the 4242 card (stripe_pay.mjs refuses anything that
// is not a cs_test_ session on a sandbox page). args {abandon}.
import { HarnessError, check, drive, equal, fail, textOf, until, where } from "./lib.mjs"
import { allowanceCard, matches, overview, planCard, upgradeOffer } from "./billing.mjs"
import { main, open } from "./pages.mjs"
import { payTestCheckout, testCheckoutURL } from "./stripe_pay.mjs"

const testPortalURL = (url) => /^https:\/\/billing\.stripe\.com\/p\/session(\/[^?#]*)?\?([^#]*&)?secret=test_/.test(url ?? "")
const PRO = /Plan\s+Pro · \$8\/month/

await drive(async (h) => {
  const page = await h.page({ timezoneId: "UTC", viewport: { width: 1280, height: 1600 } })
  h.step("Free before the upgrade")
  const before = await overview(h, page)
  equal(before.state, "free", "the billing state before the upgrade")
  await planCard(h, page, before, "/billing before the upgrade")

  h.step("Upgrade opens a Stripe test-mode Checkout")
  const { consent, offer } = await upgradeOffer(page)
  await consent.click()
  await offer.click()
  await page.waitForURL((url) => url.hostname === "checkout.stripe.com", { timeout: 90000, waitUntil: "commit" }).catch(async () => fail(`Upgrade did not open Checkout: at ${where(page)}: ${await textOf(page)}`))
  if (!testCheckoutURL(page.url())) throw new HarnessError("Upgrade opened a Checkout that is not a test-mode session: refusing to continue")

  if (h.args.abandon) {
    // sabotage: the buyer never pays
    await page.goto(h.origin + "/billing")
  } else {
    h.step("pay with the test card")
    await payTestCheckout(page)
    await page.waitForURL((url) => url.href.startsWith(h.origin + "/billing"), { timeout: 180000, waitUntil: "commit" }).catch(async () => fail(`Checkout did not return to the console: at ${where(page)}: ${await textOf(page)}`))
  }

  h.step("the paid plan card")
  await matches(main(page), {
    '"Plan Pro · $8/month"': (text) => PRO.test(text) && !/Confirming payment/.test(text),
    "a renewal date": (text) => /Renews \w{3} \d{1,2}, \d{4}/.test(text),
    "the 100 GB allowance": (text) => /of 100 GB used/.test(text),
  }, "/billing after paying", 150000)

  h.step("limits are raised")
  const after = await overview(h, page)
  equal(after.state, "active", "the billing state after paying")
  equal(after.product_code, "pro-month", "the product after paying")
  check(after.allowance_bytes > before.allowance_bytes, `the allowance did not rise (${before.allowance_bytes} -> ${after.allowance_bytes})`)
  const raised = []
  for (const [name, limit] of Object.entries(after.limits)) {
    const old = before.limits[name]
    check(!old || limit.limit >= old.limit, `the ${name} limit fell from ${old?.limit} to ${limit.limit}`)
    if (old && limit.limit > old.limit) raised.push(name)
  }
  check(raised.length > 0, `no limit is higher on Pro: ${JSON.stringify(after.limits)}`)

  h.step("a reload keeps the paid plan, on /billing and /usage")
  await page.reload({ waitUntil: "domcontentloaded" })
  await matches(main(page), { '"Plan Pro · $8/month" after reload': (text) => PRO.test(text) }, "/billing reloaded")
  await planCard(h, page, await overview(h, page), "/billing on Pro")
  await allowanceCard(h, page, await overview(h, page), "/usage on Pro")

  h.step("the receipt")
  await open(h, page, "/billing", { what: "/billing for the receipt" })
  const popup = h.main.waitForEvent("page", { timeout: 20000 }).catch(() => null)
  await main(page).getByRole("button", { name: "Manage billing" }).first().click()
  let portal = page
  await until(async () => {
    if (testPortalURL(page.url())) return true
    const other = await popup
    if (other && testPortalURL(other.url())) {
      portal = other
      return true
    }
    return false
  }, 90000, "Manage billing opens the test-mode billing portal")
  // Stripe's portal opens on Overview (the plan card, "$8.00 due <date>"); its invoices are under the History tab (screenshot of
  // 2026-12-17). The older layout had no such tab and listed them on the page.
  await portal.getByText("History", { exact: true }).first().click({ timeout: 20000 }).catch(() => {})
  // The whole page, not what follows an "Invoice history" heading: Stripe words and places that heading itself, and a
  // failure that found no heading (2026-12-17, 3 of 3) said nothing of what the portal did show.
  let history = ""
  await until(async () => {
    history = await portal.locator("body").innerText().catch(() => "")
    return /\$8\.00[\s\S]{0,80}\bPaid\b|\bPaid\b[\s\S]{0,80}\$8\.00/.test(history) // one row, not a price and a word apart
  }, 60000, "the portal's invoice history lists the paid $8.00 invoice").catch(async (error) => {
    await h.shot(portal, "receipt-missing").catch(() => {})
    fail(`${error.message}; at ${where(portal)}; the portal shows: ${history.replace(/\s+/g, " ").slice(0, 400)}`)
  })
  await h.shot(portal, "receipt")

  h.noServerErrors("the upgrade")
  return { raised }
})
