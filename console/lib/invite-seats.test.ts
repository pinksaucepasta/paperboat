import { afterEach, expect, test } from "bun:test"
import { QueryClient } from "@tanstack/react-query"
import type { Workspace } from "@/lib/api"
import type { BillingWorkspace } from "@/lib/billing"
import { freeSeats, inviteAll, seatNeed, type SeatPurchase } from "@/lib/invite-seats"

const workspace = { id: "acme", name: "Acme", kind: "team", role: "owner" } as Workspace
const billingOf = (over: object = {}) =>
  ({
    id: "team:acme",
    state: "active",
    can_manage: true,
    granted: false,
    product_code: "team-month",
    cancel_at_period_end: false,
    seats_bought: 2,
    seats_used: 2,
    members: 1,
    ...over,
  }) as unknown as BillingWorkspace
const need = (over: object, count = 1) => seatNeed(billingOf(over), count, 1)

test("the seats missing are counted against what the server lets the team fill", () => {
  expect(need({})).toMatchObject({ invitations: 1, missing: 1, quantity: 3, way: "buy" })
  expect(need({ seats_bought: 3 }).missing).toBe(0)
  // Nobody who needs a seat: nothing is missing, however full the team is.
  expect(need({ seats_used: 5 }, 0).missing).toBe(0)
  // Seats that go at the next date are not free now.
  expect(need({ seats_bought: 5, scheduled_seats: 2 })).toMatchObject({ missing: 1, quantity: 3 })
  // Granted seats replace the bought ones.
  expect(need({ seats_bought: 9, seats_granted: 2 })).toMatchObject({ missing: 1, way: "fixed" })
  expect(freeSeats(billingOf({ seats_granted: 20 }))).toBe(18)
})

test("who cannot buy seats is not offered to", () => {
  expect(need({ can_manage: false }).way).toBe("ask")
  expect(need({ granted: true, seats_granted: 2 }).way).toBe("granted")
  expect(need({ product_code: undefined }).way).toBe("plan")
})

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

/** The team's seats on a server: a key buys once, an invitation needs a free seat. */
function server({
  pay = () => 200,
  refuse = [] as string[],
  noSeat = [] as string[],
  blocked = [] as string[],
  bought = 2,
  members = 2,
  scheduled,
}: {
  pay?: () => number
  refuse?: string[]
  noSeat?: string[]
  blocked?: string[]
  bought?: number
  members?: number
  scheduled?: number
} = {}) {
  const seen = { bought, charged: 0, keys: [] as string[], shown: [] as unknown[], invited: [] as string[] }
  const done = new Set<string>()
  const data = (value: unknown) => Response.json({ data: value })
  const error = (status: number, code: string) => Response.json({ error: { code, message: code } }, { status })
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const path = String(input).replace("/api/v1/", "").split("?")[0]
    const body = init?.body ? JSON.parse(String(init.body)) : {}
    const used = members + seen.invited.length
    if (path === "billing/workspaces/teams/acme/seats") {
      const key = new Headers(init?.headers).get("idempotency-key")!
      seen.keys.push(key)
      seen.shown.push(body.shown)
      const status = pay()
      if (status === 409 || (!done.has(key) && body.shown.seats_bought !== seen.bought))
        return error(409, "seats_changed")
      if (status === 402) return error(402, "payment_required")
      if (!done.has(key)) {
        done.add(key)
        seen.charged += Math.max(0, body.quantity - seen.bought)
        seen.bought = body.quantity
      }
      if (status !== 200) return error(status, "provider_outcome_unknown")
      return data(preview)
    }
    if (path === "billing/workspaces/teams/acme")
      return data({
        ...billingOf({ seats_bought: seen.bought, seats_used: used, scheduled_seats: scheduled }),
        ...overview,
      })
    if (path === "teams/acme/invitations/check")
      return data({
        items: body.emails.map((email: string) => ({
          email,
          seat: !noSeat.includes(email) && !blocked.includes(email),
          ...(blocked.includes(email) && { refused: { code: "already_member", message: "in the team" } }),
        })),
      })
    if (path === "teams/acme/invitations" && init?.method === "POST") {
      if (refuse.includes(body.email)) return error(409, "sso_domain_not_verified")
      if (used >= seen.bought) return error(409, "seat_required")
      seen.invited.push(body.email)
      return data({
        invitation_id: `i_${body.email}`,
        account_id: "",
        role: "member",
        team_id: "acme",
        expires_at: "2027-01-20T00:00:00Z",
        generation: 2,
      })
    }
    if (path === "teams/acme") return data(teamRow)
    if (/^teams\/acme\//.test(path))
      return data({
        items: [],
        next_cursor: "",
        total: 0,
        pagination: { limit: 50, offset: 0, total: 0, next_offset: null },
      })
    return error(500, "unexpected")
  }) as typeof fetch
  return seen
}
const preview = {
  amount_due_now: 500,
  currency: "usd",
  next_invoice_amount: 4500,
  next_invoice_at: "2027-01-20T00:00:00Z",
  product_code: "team-month",
  seats_bought: 2,
  priced_at: 1798700000,
}
const overview = {
  usage_bytes: 0,
  allowance_bytes: 0,
  allowance_period_start: "2026-12-01T00:00:00Z",
  allowance_period_end: "2027-01-01T00:00:00Z",
  topup_bytes_remaining: 0,
  topup_bytes_purchased: 0,
  topups: [],
  throttled: false,
  throttle_lifted: false,
  throttle_mbit: 1,
  relay_mbit: 100,
  saml_addon: false,
  browser_sign_in_required: false,
  limits: Object.fromEntries(
    ["machines", "publications", "browser_terminals", "raw_tunnels"].map((kind) => [kind, { used: 0, limit: null }]),
  ),
}
const teamRow = {
  team_id: "acme",
  display_name: "Acme",
  env_status: "none",
  owner_account: "a",
  generation: 1,
  suspended: false,
  deleted: false,
  member_count: 1,
  grant_count: 0,
  machine_count: 0,
}

/** Invites with the window showing a purchase up to `quantity` seats. */
const run = (emails: string[], purchase: { current?: SeatPurchase } = {}, quantity = 2 + emails.length) =>
  inviteAll(
    new QueryClient({ defaultOptions: { queries: { retry: false } } }),
    workspace,
    emails,
    "member",
    { quantity, preview },
    purchase,
  )

test("the seats are bought first, once, then everybody is invited", async () => {
  const seen = server()
  const { outcomes: out, seats } = await run(["b@example.test", "c@example.test"])
  expect(out.map(({ error }) => error)).toEqual([undefined, undefined])
  expect(seen).toMatchObject({ bought: 4, charged: 2, invited: ["b@example.test", "c@example.test"] })
  expect(seen.keys).toHaveLength(1)
  expect(seats).toBe(2)
  // The purchase carries the price that was shown.
  expect(seen.shown).toEqual([preview])
})

test("making a planned cut smaller is not reported as bought seats", async () => {
  server({ bought: 10, scheduled: 5, members: 5 })
  const { outcomes, seats } = await inviteAll(
    new QueryClient({ defaultOptions: { queries: { retry: false } } }),
    workspace,
    ["b@example.test"],
    "member",
    { quantity: 6, preview: { ...preview, seats_bought: 10 } },
    {},
  )
  expect(outcomes.map(({ error }) => error)).toEqual([undefined])
  expect(seats).toBe(0)
})

test("a failed payment invites nobody, and the next try is a new payment", async () => {
  const answers = [402, 200]
  const seen = server({ pay: () => answers.shift()! })
  const purchase = {}
  await expect(run(["b@example.test"], purchase)).rejects.toMatchObject({ code: "payment_required" })
  expect(seen).toMatchObject({ charged: 0, invited: [] })
  await run(["b@example.test"], purchase)
  expect(seen).toMatchObject({ charged: 1, invited: ["b@example.test"] })
  expect(new Set(seen.keys).size).toBe(2)
})

test("a payment whose outcome is unknown invites nobody and is never made twice", async () => {
  const seen = server({ pay: () => 503 })
  const purchase: { current?: SeatPurchase } = {}
  await expect(run(["b@example.test"], purchase)).rejects.toMatchObject({ code: "provider_outcome_unknown" })
  expect(seen.invited).toEqual([])
  const key = purchase.current?.key
  expect(key).toBe(seen.keys[0])
  // The seat turned out to be bought: the retry only invites.
  await run(["b@example.test"], purchase)
  expect(seen).toMatchObject({ charged: 1, keys: [key], invited: ["b@example.test"] })
})

test("an unknown outcome is asked again with the same key while the seat is not there", async () => {
  const seen = server({ pay: () => 503 })
  const purchase = { current: { quantity: 3, key: "first" } }
  await expect(run(["b@example.test"], purchase)).rejects.toThrow()
  expect(seen.keys).toEqual(["first"])
  expect(purchase.current).toEqual({ quantity: 3, key: "first" })
})

test("an invitation that fails after the payment is named, the seats stay, and a retry buys nothing", async () => {
  const refuse = ["bad@example.test"]
  const seen = server({ refuse })
  const { outcomes: out, seats } = await run(["b@example.test", "bad@example.test"])
  expect(seats).toBe(2)
  expect(out.filter(({ error }) => error).map(({ email }) => email)).toEqual(["bad@example.test"])
  expect(seen).toMatchObject({ bought: 4, charged: 2 })
  refuse.length = 0
  await run(["bad@example.test"])
  expect(seen).toMatchObject({ bought: 4, charged: 2, invited: ["b@example.test", "bad@example.test"] })
  expect(seen.keys).toHaveLength(1)
})

test("seats that changed since the price was shown are not bought", async () => {
  // Somebody bought up to 3 meanwhile: two people now need one seat, not two.
  const seen = server({ bought: 3 })
  await expect(run(["b@example.test", "c@example.test"])).rejects.toMatchObject({ code: "seats_changed" })
  expect(seen).toMatchObject({ charged: 0, invited: [] })
  // Enough of them meanwhile: nothing to pay.
  const enough = server({ bought: 10 })
  await run(["b@example.test"])
  expect(enough).toMatchObject({ keys: [], charged: 0, invited: ["b@example.test"] })
})

test("a price that changed on the server charges nothing and invites nobody", async () => {
  const seen = server({ pay: () => 409 })
  await expect(run(["b@example.test"])).rejects.toMatchObject({ code: "seats_changed" })
  expect(seen).toMatchObject({ charged: 0, invited: [] })
})

test("no seat is bought for an address that needs none, or that the server refuses", async () => {
  const open = server({ bought: 3, noSeat: ["b+again@example.test"] })
  await run(["b+again@example.test"])
  expect(open.keys).toEqual([])
  const refusing = server({ blocked: ["in@example.test"] })
  await expect(run(["new@example.test", "in@example.test"])).rejects.toMatchObject({ code: "invitation_refused" })
  expect(refusing).toMatchObject({ keys: [], invited: [] })
})
