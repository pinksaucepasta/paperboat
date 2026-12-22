import { expect, test } from "bun:test"
import { planFacts, seatsUsedLabel, type BillingProduct } from "@/lib/billing"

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
      limits: { machines: 1200, publications: 30, browser_terminals: 40, public_tcp: 5, ...limits },
    },
    ...over,
  }) as unknown as BillingProduct

test("a plan is described with the server's limits", () => {
  expect(planFacts(plan({}, {}))).toEqual([
    "70.0 GB a month through Paperboat’s edges and relays, then 512 kbit/s. Direct connections are free and unlimited.",
    "1,200 machines, 30 previews & tunnels, 40 browser terminals",
    "Public links open without signing in, and 5 public TCP and UDP tunnels",
    "50 Mbit/s through relays",
  ])
  const none = { machines: null, publications: null, browser_terminals: null }
  expect(planFacts(plan({ catalog_type: "team_subscription" }, none)).slice(0, 3)).toEqual([
    "70.0 GB a month per seat, shared by the team, through Paperboat’s edges and relays, then 512 kbit/s. Direct connections are free and unlimited.",
    "Unlimited machines, unlimited previews & tunnels, unlimited browser terminals",
    "Public links open without signing in, and 5 public TCP and UDP tunnels per seat",
  ])
  expect(planFacts({ ...plan({}, {}), plan: undefined })).toEqual([])
})
