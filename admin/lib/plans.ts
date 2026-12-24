import type { Schemas } from "@/lib/api"

type Plan = Schemas["AdminPlan"]
type Limits = Plan["limits"]
type Above = "traffic" | "machines" | "publications" | "browser_terminals" | "raw_tunnels"

export type PlanField = {
  key: keyof Limits | "price_month" | "price_year"
  label: string
  unit?: string
  /** How many of the stored unit one typed unit is. */
  scale?: number
  /** Whole numbers from this one on. */
  least?: number
  price?: "price_month" | "price_year"
  perSeat?: boolean
  /** On Team only there to protect us. */
  ceiling?: boolean
  /** Whose number of customers above it the server counts. */
  counts?: Above
}

/** A plan's fields in the order they are shown. */
export const planFields: PlanField[] = [
  { key: "price_month", label: "Price a month", unit: "$", scale: 100, price: "price_month", perSeat: true },
  { key: "price_year", label: "Price a year", unit: "$", scale: 100, price: "price_year", perSeat: true },
  { key: "traffic_bytes", label: "Traffic a month", unit: "GB", scale: 1e9, perSeat: true, counts: "traffic" },
  { key: "machines", label: "Machines", least: 1, ceiling: true, counts: "machines" },
  { key: "publications", label: "Tunnels", least: 1, ceiling: true, counts: "publications" },
  { key: "raw_tunnels", label: "TCP and UDP tunnels", least: 0, perSeat: true, counts: "raw_tunnels" },
  { key: "browser_terminals", label: "Browser terminals", least: 1, ceiling: true, counts: "browser_terminals" },
  { key: "viewers_per_shared_terminal", label: "Viewers of a shared terminal", least: 1 },
  { key: "relay_mbit", label: "Relay speed", unit: "Mbit/s" },
  { key: "slow_mbit", label: "Speed once traffic is used up", unit: "Mbit/s" },
]

type Typed = Record<PlanField["key"], string>

const storedOf = (plan: Plan, key: PlanField["key"]) =>
  key === "price_month" || key === "price_year" ? plan[key] : plan.limits[key]

/** The plan as its fields show it. */
export function fieldsOf(plan: Plan): Typed {
  return Object.fromEntries(
    planFields.map((f) => [
      f.key,
      storedOf(plan, f.key) === null ? "" : String(storedOf(plan, f.key)! / (f.scale ?? 1)),
    ]),
  ) as Typed
}

const smaller = (before: number | null, after: number | null) => before !== null && after !== null && after < before

export const isLower = (before: Limits, after: Limits) =>
  (Object.keys(before) as (keyof Limits)[]).some((k) => smaller(before[k], after[k]))

/** What was typed as the server takes it, what is wrong with it, and which numbers got lower. The server decides the rest. */
export function changedPlan(plan: Plan, typed: Typed) {
  const values = {} as Record<PlanField["key"], number | null>
  const wrong: Partial<Record<PlanField["key"], string>> = {}
  const lower: Partial<Record<PlanField["key"], boolean>> = {}
  let changed = false
  for (const f of planFields) {
    const before = storedOf(plan, f.key)
    if (f.price && before === null) {
      values[f.key] = null
      continue
    }
    const number = Number(typed[f.key].replaceAll(",", ""))
    const value = f.scale ? Math.round(number * f.scale) : number
    values[f.key] = value
    if (typed[f.key].trim() === "" || !Number.isFinite(value) || value < 0) wrong[f.key] = "Use a number."
    else if (f.least !== undefined && (!Number.isInteger(value) || value < f.least))
      wrong[f.key] = f.least === 0 ? "Use a whole number." : `Use a whole number from ${f.least}.`
    else if (f.price && value < 100) wrong[f.key] = "At least $1."
    lower[f.key] = smaller(before, value)
    changed ||= value !== before
  }
  const { price_month, price_year, ...limits } = values
  return {
    limits: limits as Limits,
    price_month,
    price_year,
    wrong,
    lower,
    changed,
    ok: Object.keys(wrong).length === 0,
  }
}
