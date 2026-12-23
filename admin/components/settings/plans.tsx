"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { ChoiceField, optionsOf, TextField } from "@/components/fields"
import { Panel } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { operatorAction, useApiQuery, useCan, type Data, type Schemas } from "@/lib/api"
import { formatMoney } from "@/lib/figures"
import { formatBytes } from "@/lib/format"
import { useAllPages } from "@/lib/paging"

type Plan = Schemas["AdminBillingProduct"]
type Policy = Data<"/v1/admin/config/billing">

const GB = 1_000_000_000
/** The one amount of extra traffic the server sells (billing.TopupUnitBytes). */
const topUp = 100 * GB
const types = { personal_subscription: "Personal plan", team_subscription: "Team plan", top_up: "Extra traffic", team_addon: "Team add-on" }

const gigabytes = (bytes: number | null) => (bytes === null ? "" : String(bytes / GB))
/** What was typed as bytes: null when empty, undefined when it is not an amount. */
function bytesOf(typed: string): number | null | undefined {
  if (typed.trim() === "") return null
  const bytes = Math.round(Number(typed) * GB)
  return Number.isSafeInteger(bytes) && bytes >= 0 ? bytes : undefined
}

/** Free among the plans: always there, once. It is no product, so it can’t be added, removed or taken off sale. */
const freePlan = (policy: Policy): Plan => ({ code: "free", display_name: "Free", catalog_type: "personal_subscription", price_id: "", product_id: "", unit_amount: 0, currency: "usd", interval: "", allowance_bytes: policy.personal_allowance_bytes, bytes_amount: null, active: true, version: 0, price_verified: true })
const isFree = (p: Plan) => p.version === 0

function included(p: Plan): string {
  if (p.bytes_amount) return `Adds ${formatBytes(p.bytes_amount)}`
  if (p.catalog_type === "team_addon") return "None"
  if (p.allowance_bytes === null) return isFree(p) ? "No limit" : "Same as Free"
  return `${formatBytes(p.allowance_bytes)}${p.catalog_type === "team_subscription" ? " per seat" : ""}`
}

function TrafficField({ value, onChange, required }: { value: string; onChange: (v: string) => void; required?: boolean }) {
  const bytes = bytesOf(value)
  const wrong = bytes === undefined || (required && bytes === null)
  return <TextField label="Traffic included" value={value} onChange={onChange} inputMode="decimal" wrong={wrong} hint={wrong ? "Use a number." : required ? "In GB a month." : "In GB a month. Empty for as much as Free."} />
}

/** Add a plan, or change one: what Stripe charges is fixed once it exists. */
function PlanDialog({ plan, ...control }: { plan?: Plan } & DialogControl) {
  const [name, setName] = useState(plan?.display_name ?? "")
  const [code, setCode] = useState(plan?.code ?? "")
  const [price, setPrice] = useState(plan?.price_id ?? "")
  const [type, setType] = useState(plan?.catalog_type ?? "personal_subscription")
  const [active, setActive] = useState(plan?.active ?? false)
  const [traffic, setTraffic] = useState(gigabytes(plan?.allowance_bytes ?? null))
  const own = type === "personal_subscription"
  const codeOk = /^[a-z][a-z0-9_-]{1,63}$/.test(code)
  return (
    <ActionDialog
      {...control}
      title={plan ? `Change ${plan.display_name}` : "Add a plan"}
      description={plan ? "Its price can’t change: add a plan with the new price and take this one off sale." : "The price is checked with Stripe before it is saved."}
      target={code || "plan"}
      submitLabel={plan ? "Save" : "Add plan"}
      valid={codeOk && name.trim() !== "" && price.trim() !== "" && (!own || bytesOf(traffic) !== undefined)}
      run={(h) =>
        operatorAction("PUT", `/v1/admin/billing/products/${encodeURIComponent(code)}`, h, {
          version: plan?.version ?? 0,
          display_name: name.trim(),
          provider_price_id: price.trim(),
          catalog_type: type,
          active,
          allowance_bytes: own ? bytesOf(traffic) : null,
          bytes_amount: type === "top_up" ? topUp : null,
        })
      }
    >
      <TextField label="Name" value={name} onChange={setName} maxLength={120} hint="What customers see." />
      {!plan && (
        <>
          <ChoiceField label="Kind" value={type} onChange={setType} options={optionsOf(types)} />
          <TextField label="Price in Stripe" value={price} onChange={setPrice} placeholder="price_…" spellCheck={false} />
          <TextField label="Short name" value={code} onChange={setCode} placeholder="pro_monthly" spellCheck={false} wrong={code !== "" && !codeOk} hint={code !== "" && !codeOk ? "Lowercase letters, numbers, - and _." : "Used by our programs. It can’t change later."} />
        </>
      )}
      {own && <TrafficField value={traffic} onChange={setTraffic} />}
      {type === "top_up" && <p className="text-sm text-muted-foreground">Each one adds {formatBytes(topUp)}.</p>}
      {type === "team_subscription" && <p className="text-sm text-muted-foreground">Its traffic for each seat is set in the server’s configuration.</p>}
      <label className="flex items-center gap-2 text-sm">
        <Checkbox checked={active} onCheckedChange={(v) => setActive(v === true)} />
        On sale
      </label>
    </ActionDialog>
  )
}

/** Free is no product: its traffic is a setting. */
function FreeDialog({ policy, ...control }: { policy: Policy } & DialogControl) {
  const [traffic, setTraffic] = useState(gigabytes(policy.personal_allowance_bytes))
  const bytes = bytesOf(traffic)
  return (
    <ActionDialog
      {...control}
      title="Change Free"
      description="Counts from each customer’s next month, and for a team whose plan ended."
      target="billing-policy"
      submitLabel="Save"
      valid={typeof bytes === "number"}
      run={(h) => operatorAction("PUT", "/v1/admin/config/billing", h, { personal_allowance_bytes: bytes, revision: policy.revision })}
    >
      <TrafficField value={traffic} onChange={setTraffic} required />
    </ActionDialog>
  )
}

const every: Record<string, string> = { month: " a month", year: " a year" }

/** What we sell and what is included. */
export function Plans() {
  const admin = useCan("admin")
  const [adding, setAdding] = useState(false)
  const plans = useAllPages<Plan>("/v1/admin/billing/products", "products")
  const policy = useApiQuery<Policy>(["billing-policy"], "/v1/admin/config/billing")
  const failed = [plans, policy].find((q) => q.isError && !q.data)
  return (
    <>
      <Panel
        title="Plans"
        action={
          admin && (
            <Button size="lg" onClick={() => setAdding(true)}>
              Add plan
            </Button>
          )
        }
      >
        {failed?.error ? (
          <ErrorBlock what="the plans" error={failed.error} retry={() => failed.refetch()} />
        ) : (
          <Table
            items={plans.data && policy.data && [freePlan(policy.data), ...[...plans.data].sort((a, b) => Number(b.active) - Number(a.active))]}
            placeholders={5}
            rowKey={(p) => p.code}
            empty="No plans yet."
            actions={admin ? (p) => [{ key: "change", label: "Change", dialog: (c) => (isFree(p) && policy.data ? <FreeDialog {...c} policy={policy.data} /> : <PlanDialog {...c} plan={p} />) }] : undefined}
            columns={[
              { header: "Plan", cell: (p) => <Name title={p.display_name} below={isFree(p) ? "Free plan" : (types[p.catalog_type as keyof typeof types] ?? p.catalog_type)} wrong={p.active ? undefined : "off"} /> },
              { header: "Price", className: "w-36", cell: (p) => (isFree(p) ? "Free" : `${formatMoney(p.unit_amount, p.currency)}${every[p.interval] ?? ""}`) },
              { header: "Traffic included", className: "hidden w-40 sm:table-cell", cell: included },
              { header: "State", className: "hidden w-40 md:table-cell", cell: (p) => (p.active ? p.price_verified ? <span className="text-foreground">On sale</span> : <span className="text-destructive">Price not checked</span> : "Not on sale") },
            ]}
          />
        )}
      </Panel>
      {adding && <PlanDialog open onOpenChange={setAdding} />}
    </>
  )
}
