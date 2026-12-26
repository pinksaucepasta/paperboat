"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { TextField } from "@/components/fields"
import { Facts, Panel, type Fact } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/dialog"
import { useDebounced } from "@/hooks/use-debounced"
import { operatorAction, useApiQuery, useCan, type Data, type Schemas } from "@/lib/api"
import { formatMoney } from "@/lib/figures"
import { formatBytes, formatCount } from "@/lib/format"
import { useAllPages } from "@/lib/paging"
import { changedPlan, fieldsOf, isLower, planFields, type PlanField } from "@/lib/plans"

type Product = Schemas["AdminBillingProduct"]
type Plan = Schemas["AdminPlan"]

const names = { free: "Free", pro: "Pro", team: "Team" } satisfies Record<Plan["plan"], string>
const addons = { sso: "SSO", scim: "SCIM", sso_scim: "SSO + SCIM" }

function planPrice(p: Plan): string {
  if (p.plan === "free") return "Free"
  const at = (cents: number | null, per: string) => (cents === null ? [] : [`${formatMoney(cents, "usd")} ${per}`])
  const prices = [...at(p.price_month, "a month"), ...at(p.price_year, "a year")]
  return prices.length === 0 ? "No price yet" : `${prices.join(", ")}${p.plan === "team" ? ", per seat" : ""}`
}

/** A phone's row has room for the first price; the plan's dialog has the rest. */
const Price = ({ text }: { text: string }) => (
  <>
    <span className="sm:hidden">
      {text.split(", ")[0]}
      {text.endsWith(", per seat") && " per seat"}
    </span>
    <span className="max-sm:hidden">{text}</span>
  </>
)

/** What the products that sell one extra cost. */
function priceOf(products: Product[]): string {
  const at = (interval: string, per: string) =>
    products.filter((p) => p.interval === interval).map((p) => `${formatMoney(p.unit_amount, p.currency)}${per}`)
  return [...at("month", " a month"), ...at("year", " a year"), ...at("one_time", "")].join(", ") || "No price yet"
}

/** What can be bought on top of a plan. */
function extraRows(products: Product[]) {
  return [
    ...Object.entries(addons).map(([addon, name]) => ({
      name,
      price: priceOf(products.filter((p) => p.code === `addon-${addon}-${p.interval}`)),
    })),
    ...products
      .filter((p) => p.catalog_type === "top_up")
      .map((p) => ({ name: `${formatBytes(p.bytes_amount ?? 0)} more`, price: priceOf([p]) })),
  ]
}

/** Everything the plan includes and costs, for who may only look. */
function PlanFacts({ plan, open, onOpenChange }: { plan: Plan } & DialogControl) {
  const typed = fieldsOf(plan)
  const team = plan.plan === "team"
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="max-h-[90svh] gap-4 overflow-y-auto sm:max-w-md">
        <DialogHeader>
          <DialogTitle>{names[plan.plan]}</DialogTitle>
        </DialogHeader>
        <Facts
          single
          rows={[
            ["Price", planPrice(plan)],
            ...planFields
              .filter((f) => !f.price)
              .map((f): Fact => [
                f.label,
                `${formatCount(Number(typed[f.key]))}${f.unit ? ` ${f.unit}` : ""}${team && f.perSeat ? ", per seat" : ""}`,
              ]),
          ]}
        />
      </DialogContent>
    </Dialog>
  )
}

/** Everything the plan includes and costs, each of it a field. */
function PlanDialog({ plan, ...control }: { plan: Plan } & DialogControl) {
  const [typed, setTyped] = useState(() => fieldsOf(plan))
  const team = plan.plan === "team"
  const next = changedPlan(plan, typed)
  const lower = next.ok && isLower(plan.limits, next.limits)
  const { traffic_bytes, machines, publications, browser_terminals, raw_tunnels } = next.limits
  const counted = useDebounced(
    lower
      ? new URLSearchParams(
          Object.entries({ traffic_bytes, machines, publications, browser_terminals, raw_tunnels }).map(([k, v]) => [
            k,
            String(v),
          ]),
        ).toString()
      : "",
    400,
  )
  const above = useApiQuery<Data<"/v1/admin/plans/{plan}/above">>(
    ["plan-above", plan.plan, counted],
    counted ? `/v1/admin/plans/${plan.plan}/above?${counted}` : null,
  )

  function hint(f: PlanField): string | undefined {
    if (next.wrong[f.key]) return next.wrong[f.key]
    const more = lower && f.counts && next.lower[f.key] ? (above.data?.[f.counts] ?? 0) : 0
    if (more > 0) return `${formatCount(more)} ${more === 1 ? "customer uses" : "customers use"} more now.`
    if (team && f.ceiling) return "Safety limit, sold as unlimited."
    return undefined
  }
  const field = (f: PlanField) => (
    <TextField
      key={f.key}
      label={`${f.label}${f.unit ? ` (${f.unit})` : ""}${team && f.perSeat ? ", per seat" : ""}`}
      value={typed[f.key]}
      onChange={(v) => setTyped({ ...typed, [f.key]: v })}
      inputMode="decimal"
      disabled={f.price && plan[f.price] === null}
      wrong={next.wrong[f.key] !== undefined}
      hint={f.price && plan[f.price] === null ? "Not in Stripe yet." : hint(f)}
    />
  )
  return (
    <ActionDialog
      {...control}
      wide
      title={names[plan.plan]}
      target={plan.plan}
      submitLabel="Save"
      pendingLabel="Saving…"
      valid={next.ok && next.changed}
      run={(h) =>
        operatorAction("PUT", `/v1/admin/plans/${plan.plan}`, h, {
          limits: next.limits,
          price_month: next.price_month,
          price_year: next.price_year,
          revision: plan.revision,
        })
      }
    >
      {plan.plan !== "free" && (
        <div className="flex flex-col gap-2">
          <div className="grid gap-4 sm:grid-cols-2">{planFields.filter((f) => f.price).map(field)}</div>
          <p className="text-xs text-muted-foreground">
            New customers pay a new price. Anyone already paying keeps theirs.
          </p>
        </div>
      )}
      <div className="grid items-start gap-4 sm:grid-cols-2">{planFields.filter((f) => !f.price).map(field)}</div>
      {lower && (
        <p className="text-xs text-muted-foreground">
          Nothing stops: anyone with more keeps it and can’t add another. Less traffic counts from each customer’s next
          month.
        </p>
      )}
    </ActionDialog>
  )
}

/** The plan's name opens it. */
function PlanName({ plan }: { plan: Plan }) {
  const [open, setOpen] = useState(false)
  const Opened = useCan("admin") ? PlanDialog : PlanFacts
  return (
    <>
      <Name title={names[plan.plan]} onOpen={() => setOpen(true)} />
      {open && <Opened plan={plan} open onOpenChange={setOpen} />}
    </>
  )
}

/** What we sell and what is included. */
export function Plans() {
  const products = useAllPages<Product>("/v1/admin/billing/products", "products")
  const plans = useApiQuery<Data<"/v1/admin/plans">>(["plans"], "/v1/admin/plans")
  const failed = [products, plans].find((q) => q.isError && !q.data)
  if (failed?.error) return <ErrorBlock what="the plans" error={failed.error} retry={() => failed.refetch()} />
  const sold = products.data?.filter((p) => p.active && p.price_verified)
  return (
    <>
      <Panel title="Plans">
        <Table
          items={plans.data?.plans}
          placeholders={3}
          rowKey={(p) => p.plan}
          empty="No plans."
          columns={[
            { header: "Plan", cell: (p) => <PlanName plan={p} /> },
            { header: "Price", cell: (p) => <Price text={planPrice(p)} /> },
            {
              header: "Traffic included",
              className: "hidden w-44 sm:table-cell xl:w-[18%]",
              cell: (p) => `${formatBytes(p.limits.traffic_bytes)}${p.plan === "team" ? " per seat" : ""}`,
            },
          ]}
        />
      </Panel>
      <Panel title="Extras">
        <Table
          items={sold && extraRows(sold)}
          placeholders={4}
          rowKey={(r) => r.name}
          empty="No extras."
          columns={[
            { header: "Extra", cell: (r) => <Name title={r.name} /> },
            { header: "Price", cell: (r) => <Price text={r.price} /> },
          ]}
        />
      </Panel>
    </>
  )
}
