import { expect, test } from "bun:test"
import { comparePlans, seatsUsedLabel, type BillingProduct, type BillingWorkspace } from "@/lib/billing"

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
  browser_sign_in_required: true,
  limits: {
    machines: { used: 2, limit: 100 },
    publications: { used: 0, limit: 3 },
    browser_terminals: { used: 0, limit: 4 },
    public_tcp: { used: 0, limit: 0 },
    public_udp: { used: 0, limit: 0 },
  },
} as unknown as BillingWorkspace
const rows = (product: BillingProduct) => comparePlans(free, product).map(({ label, now, next }) => [label, now, next])

test("the plan you have stands beside the one you can buy, with the server's limits", () => {
  expect(rows(plan({}, {}))).toEqual([
    ["Traffic included", "1.0 GB of 5.0 GB used", "70.0 GB a month"],
    ["Relay speed", "10 Mbit/s", "50 Mbit/s"],
    ["Machines", "2 of 100", "1,200"],
    ["Previews & tunnels", "0 of 3", "30"],
    ["Browser terminals", "0 of 4", "40"],
    ["Public TCP tunnels", "0 of 0", "5"],
    ["Public UDP tunnels", "0 of 0", "6"],
    ["Who can open links", "People you add", "Anyone"],
  ])
  const team = rows(plan({ catalog_type: "team_subscription" }, { machines: null }))
  expect(team[0][2]).toBe("70.0 GB a month per seat")
  expect(team[2][2]).toBe("Unlimited")
  expect(team[5][2]).toBe("5 per seat")
  expect(team.at(-1)).toEqual(["SSO and SCIM", "—", "Add-ons"])
  expect(rows({ ...plan({}, {}), plan: undefined })[2][2]).toBe("—")
})
