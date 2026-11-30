// What the billing and usage pages must say, compared with the billing API of the same account.
import { check, fail, see, until } from "./lib.mjs"
import { main, open } from "./pages.mjs"

const UNITS = ["B", "KB", "MB", "GB", "TB", "PB"]
export const parseBytes = (text) => {
  const found = /([\d.]+)\s*(B|KB|MB|GB|TB|PB)\b/.exec(text ?? "")
  return found ? Number(found[1]) * 1000 ** UNITS.indexOf(found[2]) : NaN
}
// the page rounds to three digits and reads a moment apart from the check
export const near = (shown, bytes) => Math.abs(parseBytes(shown) - bytes) <= Math.max(0.05 * bytes, 1000)
const flat = (text) => text.replace(/\s+/g, " ")
const number = (value) => value.toLocaleString("en-US")

export async function overview(h, page) {
  const reply = await page.request.get(`${h.origin}/api/v1/billing/workspaces/personal`, { failOnStatusCode: false })
  check(reply.ok(), `GET /api/v1/billing/workspaces/personal answered ${reply.status()}`)
  return (await reply.json()).data
}

/** Poll the visible text of locator until every {name: predicate} holds; the failure names the ones that do not. */
export async function matches(locator, wanted, what, timeout = 60000) {
  let text = ""
  let missing = []
  await until(async () => {
    text = flat(await locator.innerText({ timeout: 3000 }).catch(() => ""))
    missing = Object.entries(wanted).filter(([, holds]) => !holds(text)).map(([name]) => name)
    return missing.length === 0
  }, timeout, what, 1500).catch(() => fail(`${what}: not shown: ${missing.join("; ")}. The page says: ${text.slice(0, 500)}`))
  return text
}

export const planName = (billing) =>
  billing.product ? `${billing.product.name.replace(/^Paperboat\s+/, "").replace(/\s*\((month|year)\)$/, "")} · $${billing.product.unit_amount / 100}/${billing.product.interval}` : "Free"

/** /billing shows the plan, the allowance and the machine limit the API reports. -> the page text. */
export async function planCard(h, page, billing, what) {
  await open(h, page, "/billing", { what })
  const used = (text) => /Traffic included ([\d.]+ \S?B) of ([\d.]+ \S?B) used/.exec(text)
  return matches(main(page), {
    [`"Plan ${planName(billing)}"`]: (text) => text.includes(`Plan ${planName(billing)}`),
    "Traffic included with the API's used and allowance bytes": (text) => {
      const found = used(text)
      return Boolean(found) && near(found[1], billing.usage_bytes) && near(found[2], billing.allowance_bytes)
    },
    [`"Machines ${number(billing.limits.machines.used)} of ${number(billing.limits.machines.limit)}"`]: (text) => text.includes(`Machines ${number(billing.limits.machines.used)} of ${number(billing.limits.machines.limit)}`),
  }, what)
}

/** /usage's allowance card shows the same allowance window as the API. -> its text. */
export async function allowanceCard(h, page, billing, what) {
  await open(h, page, "/usage", { what })
  const section = page.locator("[data-fair-use]:visible").first()
  await see(page, section, `${what}: the allowance card`)
  const amount = billing.allowance_bytes + (billing.topup_bytes_purchased ?? 0)
  const end = new Date(billing.allowance_period_end)
  const text = await matches(section, {
    "used of the included amount": (value) => {
      const found = /([\d.]+ \S?B) of ([\d.]+ \S?B)(?! a month)/.exec(value)
      return Boolean(found) && near(found[1], billing.usage_bytes) && near(found[2], amount)
    },
    "the date the allowance resets": (value) => /Resets \w{3,9} \d{1,2}/.test(value),
  }, what)
  const resets = /Resets (\w{3,9}) (\d{1,2})/.exec(text)
  const shown = [resets[1].slice(0, 3), Number(resets[2])]
  // the page prints the date in the browser's time zone, which this runner keeps at UTC
  const expected = [end.toLocaleString("en-US", { month: "short", timeZone: "UTC" }), end.getUTCDate()]
  check(shown[0] === expected[0] && shown[1] === expected[1], `${what}: the card resets ${shown.join(" ")}, the API's allowance period ends ${expected.join(" ")}`)
  return { text, resets: resets[0] }
}

export async function upgradeOffer(page) {
  const consent = main(page).getByRole("checkbox").first()
  await consent.waitFor({ timeout: 60000 }).catch(() => fail("the billing page offers no upgrade (no purchase-terms checkbox)"))
  await until(() => consent.isEnabled(), 30000, "the purchase terms can be ticked")
  return { consent, offer: main(page).getByRole("button", { name: "Upgrade", exact: true }).first() }
}
