// G-20: /billing and /usage of a fresh Free account. args {breakBilling}.
import { check, drive, equal, see } from "./lib.mjs"
import { allowanceCard, overview, planCard, upgradeOffer } from "./billing.mjs"
import { main } from "./pages.mjs"

await drive(async (h) => {
  const page = await h.page({ timezoneId: "UTC", viewport: { width: 1280, height: 1600 } })
  h.step("the billing API of a fresh account")
  const billing = await overview(h, page)
  equal(billing.state, "free", "the billing state of a fresh account")
  check(billing.allowance_bytes > 0, "a fresh account has no traffic allowance")
  // sabotage: what the billing page renders (server-prefetched in the document, then refetched by the browser)
  // carries another allowance than the billing API reports
  if (h.args.wrongAllowance) {
    const corrupt = async (route) => {
      const response = await route.fetch()
      const body = (await response.text()).replace(/(allowance_bytes\\*"\s*:\s*)\d+/g, "$17000000000000")
      await route.fulfill({ response, body })
    }
    await h.main.route((url) => url.origin === h.origin && (url.pathname === "/billing" || url.pathname.startsWith("/api/v1/billing/")), corrupt)
  }

  h.step("/billing: plan card, allowance, usage and limits")
  const planText = await planCard(h, page, billing, "/billing on Free")

  h.step("/billing: the upgrade call to action")
  const { consent, offer } = await upgradeOffer(page)
  check(await offer.isDisabled(), "Upgrade is enabled before the purchase terms are ticked")
  await consent.click()
  check(/Pro\s+\$8\s+a month/.test(await main(page).innerText()), "the upgrade offer does not name Pro at $8 a month")
  await see(page, offer, "the Upgrade button")
  check(await offer.isEnabled(), "Upgrade stays disabled after the terms are ticked")

  h.step("/usage shows the same period")
  const card = await allowanceCard(h, page, billing, "/usage on Free")
  const onBilling = /(?:Bandwidth resets|Renews|Resets) (\w{3,9}) (\d{1,2})/.exec(planText.replace(/\s+/g, " "))
  if (onBilling) {
    const onUsage = /Resets (\w{3,9}) (\d{1,2})/.exec(card.resets)
    equal(`${onUsage[1].slice(0, 3)} ${onUsage[2]}`, `${onBilling[1].slice(0, 3)} ${onBilling[2]}`, "the reset date on /usage against the one on /billing")
  }
  h.noServerErrors("billing and usage of a fresh account")
  return { billing_shows_reset: Boolean(onBilling) }
})
