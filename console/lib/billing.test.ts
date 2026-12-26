import { expect, test } from "bun:test"
import type { Workspace } from "@/lib/api"
import {
  currentPlanRows,
  isCheckoutPending,
  productRows,
  renewalPaymentStatus,
  seatsUsedLabel,
  yearlySaving,
  type BillingProduct,
  type BillingWorkspace,
} from "@/lib/billing"

// The team header showed "2 of 10 seats used (of 10,000 max)": the seat cap is not something a customer plans around.
test("the seat line names seats used and bought, never the seat cap", () => {
  expect(seatsUsedLabel(2, 10)).toBe("2 of 10 seats used")
  expect(seatsUsedLabel(1200, 1500)).toBe("1,200 of 1,500 seats used")
  expect(seatsUsedLabel(2, 10)).not.toContain("max")
})

const plan = (over: object, limits: object) =>
  ({
    catalog_type: "personal_subscription",
    plan: {
      allowance_bytes: 70e9,
      relay_mbit: 50,
      throttle_mbit: 0.512,
      limits: { machines: 1200, publications: 30, browser_terminals: 40, raw_tunnels: 5, ...limits },
    },
    ...over,
  }) as unknown as BillingProduct

const free = {
  usage_bytes: 1e9,
  allowance_bytes: 5e9,
  relay_mbit: 10,
  limits: {
    machines: { used: 2, limit: 100 },
    publications: { used: 0, limit: 3 },
    browser_terminals: { used: 0, limit: 4 },
    raw_tunnels: { used: 0, limit: 0 },
  },
} as unknown as BillingWorkspace
const values = (rows: { label: string; value: string }[]) => rows.map(({ value }) => value)

test("the current plan shows what is used of it", () => {
  expect(values(currentPlanRows(free))).toEqual([
    "1.0 GB of 5.0 GB used",
    "10 Mbit/s",
    "2 of 100",
    "0 of 3",
    "0 of 4",
    "0 of 0",
  ])
})

test("a plan card shows the server's limits in the same rows", () => {
  const pro = productRows(plan({}, {}))
  expect(values(pro)).toEqual(["70.0 GB/month", "50 Mbit/s", "1,200", "30", "40", "5"])
  expect(pro.map(({ label }) => label)).toEqual(currentPlanRows(free).map(({ label }) => label))
  const none = { machines: null, publications: null, browser_terminals: null }
  expect(values(productRows(plan({ catalog_type: "team_subscription" }, none)))).toEqual([
    "70.0 GB/seat/month",
    "50 Mbit/s",
    "Unlimited",
    "Unlimited",
    "Unlimited",
    "5/seat",
  ])
  expect(productRows({ ...plan({}, {}), plan: undefined })).toEqual([])
})

test("the yearly saving comes from one plan's two verified prices", () => {
  const price = (catalog_type: string, interval: string, unit_amount: number | null, price_verified = true) =>
    ({ catalog_type, interval, unit_amount, price_verified }) as unknown as BillingProduct
  const pro = [price("personal_subscription", "month", 800), price("personal_subscription", "year", 8000)]
  expect(yearlySaving(pro, "personal_subscription")).toBe(17) // $80 against $96, as the marketing site rounds it
  expect(yearlySaving(pro, "team_subscription")).toBeUndefined() // another plan's prices say nothing
  expect(yearlySaving(undefined, "personal_subscription")).toBeUndefined()
  expect(yearlySaving([pro[0]], "personal_subscription")).toBeUndefined()
  expect(yearlySaving([pro[0], price("personal_subscription", "year", null)], "personal_subscription")).toBeUndefined()
  expect(
    yearlySaving([pro[0], price("personal_subscription", "year", 8000, false)], "personal_subscription"),
  ).toBeUndefined()
  expect(yearlySaving([pro[0], price("personal_subscription", "year", 9600)], "personal_subscription")).toBeUndefined()
})

test("renewalPaymentStatus waits for the clock and shares grace vs paused wording", () => {
  const now = Date.parse("2027-01-10T12:00:00Z")
  const future = "2027-01-17T12:00:00Z"
  const past = "2027-01-09T12:00:00Z"
  const fmt = (iso: string) => iso.slice(0, 10)
  const personal = { kind: "personal" as const, name: "Personal", role: "owner" as const }
  const team = (role: Workspace["role"]) => ({ kind: "team" as const, name: "Blue Team", role })

  expect(renewalPaymentStatus(personal, { state: "active", can_manage: true }, now, fmt)).toEqual({ state: "ok" })
  expect(renewalPaymentStatus(personal, { state: "suspended", can_manage: true }, now, fmt)).toEqual({ state: "ok" })
  expect(
    renewalPaymentStatus(personal, { state: "past_due", paid_benefits_until: future, can_manage: true }, 0, fmt),
  ).toEqual({ state: "unknown" })
  expect(
    renewalPaymentStatus(team("owner"), { state: "unpaid", paid_benefits_until: past, can_manage: true }, 0, fmt),
  ).toEqual({ state: "unknown" })

  expect(
    renewalPaymentStatus(personal, { state: "past_due", paid_benefits_until: future, can_manage: true }, now, fmt),
  ).toEqual({
    state: "grace",
    message: "Payment failed. Pro stays until 2027-01-17, then this workspace is on Free until it is paid.",
  })
  expect(
    renewalPaymentStatus(personal, { state: "past_due", paid_benefits_until: past, can_manage: true }, now, fmt),
  ).toEqual({ state: "paused", message: "Payment failed. This workspace is on Free until it is paid." })
  expect(renewalPaymentStatus(personal, { state: "past_due", can_manage: true }, now, fmt)).toEqual({
    state: "paused",
    message: "Payment failed. This workspace is on Free until it is paid.",
  })
  expect(
    renewalPaymentStatus(
      personal,
      { state: "past_due", paid_benefits_until: "2027-01-10T12:00:00Z", can_manage: true },
      now,
      fmt,
    ),
  ).toEqual({ state: "paused", message: "Payment failed. This workspace is on Free until it is paid." })

  expect(
    renewalPaymentStatus(team("owner"), { state: "past_due", paid_benefits_until: future, can_manage: true }, now, fmt),
  ).toEqual({
    state: "grace",
    message:
      "Payment for Blue Team failed. If it isn't paid by 2027-01-17, the team pauses: nobody can reach its machines and tunnels until then.",
  })
  expect(
    renewalPaymentStatus(
      team("admin"),
      { state: "past_due", paid_benefits_until: future, can_manage: false },
      now,
      fmt,
    ),
  ).toEqual({
    state: "grace",
    message:
      "Payment for Blue Team failed. If it isn't paid by 2027-01-17, the team pauses: nobody can reach its machines and tunnels until then. Ask the owner or a billing admin to pay in Billing.",
  })
  expect(
    renewalPaymentStatus(team("admin"), { state: "unpaid", paid_benefits_until: past, can_manage: false }, now, fmt),
  ).toEqual({
    state: "paused",
    message:
      "Blue Team is paused because its payment failed. Its machines and tunnels work again as soon as it is paid. Ask the owner or a billing admin to pay in Billing.",
  })
  expect(
    renewalPaymentStatus(team("member"), { state: "past_due", paid_benefits_until: past, can_manage: false }, now, fmt),
  ).toEqual({
    state: "paused",
    message: "This team is paused because a payment failed. Ask the owner or a billing admin.",
  })
  expect(
    renewalPaymentStatus(
      team("auditor"),
      { state: "past_due", paid_benefits_until: past, can_manage: false },
      now,
      fmt,
    ),
  ).toEqual({
    state: "paused",
    message: "This team is paused because a payment failed. Ask the owner or a billing admin.",
  })
})

test("checkout confirmation stays active until a non-granted plan arrives", () => {
  expect(isCheckoutPending(null, undefined)).toBe(false)
  expect(isCheckoutPending(1_000, undefined)).toBe(true)
  expect(isCheckoutPending(1_000, { product_code: "", granted: false })).toBe(true)
  expect(isCheckoutPending(1_000, { product_code: "pro-month", granted: true })).toBe(true)
  expect(isCheckoutPending(1_000, { product_code: "pro-month", granted: false })).toBe(false)
})
