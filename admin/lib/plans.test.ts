import { expect, test } from "bun:test"
import type { Schemas } from "@/lib/api"
import { changedPlan, fieldsOf, isLower } from "@/lib/plans"

const pro: Schemas["AdminPlan"] = {
  plan: "pro",
  limits: {
    traffic_bytes: 1e11,
    machines: 1000,
    publications: 100,
    browser_terminals: 100,
    raw_tunnels: 10,
    viewers_per_shared_terminal: 50,
    relay_mbit: 100,
    slow_mbit: 0.512,
  },
  price_month: 800,
  price_year: null,
  revision: 2,
}

test("a plan’s fields go back to the server as they came", () => {
  const typed = fieldsOf(pro)
  expect([typed.traffic_bytes, typed.price_month, typed.price_year, typed.slow_mbit]).toEqual(["100", "8", "", "0.512"])
  const same = changedPlan(pro, typed)
  expect([same.ok, same.changed]).toEqual([true, false])
  expect(same.limits).toEqual(pro.limits)
  expect([same.price_month, same.price_year]).toEqual([800, null])
})

test("what is typed is counted in the stored unit, and what got lower is known", () => {
  const next = changedPlan(pro, { ...fieldsOf(pro), traffic_bytes: "2.5", price_month: "19.99", machines: "1,200" })
  expect([next.ok, next.changed, next.limits.traffic_bytes, next.price_month, next.limits.machines]).toEqual([
    true,
    true,
    2.5e9,
    1999,
    1200,
  ])
  expect([next.lower.traffic_bytes, next.lower.machines, isLower(pro.limits, next.limits)]).toEqual([true, false, true])
  expect(isLower(pro.limits, { ...pro.limits, machines: 1001 })).toBe(false)
})

test("what is no number, too little or not whole is said at its field", () => {
  const { wrong, ok } = changedPlan(pro, {
    ...fieldsOf(pro),
    machines: "0",
    raw_tunnels: "1.5",
    relay_mbit: "fast",
    price_month: "0.5",
    traffic_bytes: "",
  })
  expect(ok).toBe(false)
  expect(wrong).toEqual({
    machines: "Use a whole number from 1.",
    raw_tunnels: "Use a whole number.",
    relay_mbit: "Use a number.",
    price_month: "At least $1.",
    traffic_bytes: "Use a number.",
  })
})
