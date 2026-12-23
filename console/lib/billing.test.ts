import { expect, test } from "bun:test"
import { currentPlanRows, productRows, seatsUsedLabel, type BillingProduct, type BillingWorkspace } from "@/lib/billing"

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
      limits: { machines: 1200, publications: 30, browser_terminals: 40, public_tcp: 5, public_udp: 6, ...limits },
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
    public_tcp: { used: 0, limit: 0 },
    public_udp: { used: 0, limit: 0 },
  },
} as unknown as BillingWorkspace
const values = (rows: { label: string; value: string }[]) => rows.map(({ value }) => value)

test("the current plan shows what is used of it", () => {
  expect(values(currentPlanRows(free))).toEqual(["1.0 GB of 5.0 GB used", "10 Mbit/s", "2 of 100", "0 of 3", "0 of 4", "0 of 0", "0 of 0"])
})

test("a plan card shows the server's limits in the same rows", () => {
  const pro = productRows(plan({}, {}))
  expect(values(pro)).toEqual(["70.0 GB/month", "50 Mbit/s", "1,200", "30", "40", "5", "6"])
  expect(pro.map(({ label }) => label)).toEqual(currentPlanRows(free).map(({ label }) => label))
  const none = { machines: null, publications: null, browser_terminals: null }
  expect(values(productRows(plan({ catalog_type: "team_subscription" }, none)))).toEqual([
    "70.0 GB/seat/month",
    "50 Mbit/s",
    "Unlimited",
    "Unlimited",
    "Unlimited",
    "5/seat",
    "6/seat",
  ])
  expect(productRows({ ...plan({}, {}), plan: undefined })).toEqual([])
})
