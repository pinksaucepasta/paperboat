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
/** What was typed as bytes: null when empty (nothing included), undefined when it is not an amount. */
function bytesOf(typed: string): number | null | undefined {
  if (typed.trim() === "") return null
  const bytes = Math.round(Number(typed) * GB)
  return Number.isSafeInteger(bytes) && bytes >= 0 ? bytes : undefined
}
const included = (bytes: number | null) => (bytes === null ? "None" : formatBytes(bytes))

function TrafficField({ label, value, onChange }: { label: string; value: string; onChange: (v: string) => void }) {
  const wrong = bytesOf(value) === undefined
  return <TextField label={label} value={value} onChange={onChange} inputMode="decimal" wrong={wrong} hint={wrong ? "Use a number." : "In GB a month. Empty for none."} />
}

/** Add a plan, or change one: what Stripe charges is fixed once it exists. */
function PlanDialog({ plan, ...control }: { plan?: Plan } & DialogControl) {
  const [name, setName] = useState(plan?.display_name ?? "")
  const [code, setCode] = useState(plan?.code ?? "")
  const [price, setPrice] = useState(plan?.price_id ?? "")
  const [type, setType] = useState(plan?.catalog_type ?? "personal_subscription")
  const [active, setActive] = useState(plan?.active ?? false)
  const [traffic, setTraffic] = useState(gigabytes(plan?.allowance_bytes ?? null))
  const extra = type === "top_up"
  const codeOk = /^[a-z][a-z0-9_-]{1,63}$/.test(code)
  return (
    <ActionDialog
      {...control}
      title={plan ? `Change ${plan.display_name}` : "Add a plan"}
      description={plan ? "Its price can’t change: add a plan with the new price and take this one off sale." : "The price is checked with Stripe before it is saved."}
      target={code || "plan"}
      submitLabel={plan ? "Save" : "Add plan"}
      valid={codeOk && name.trim() !== "" && price.trim() !== "" && (extra || bytesOf(traffic) !== undefined)}
      run={(h) =>
        operatorAction("PUT", `/v1/admin/billing/products/${encodeURIComponent(code)}`, h, {
          version: plan?.version ?? 0,
          display_name: name.trim(),
          provider_price_id: price.trim(),
          catalog_type: type,
          active,
          allowance_bytes: extra ? null : bytesOf(traffic),
          bytes_amount: extra ? topUp : null,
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
      {extra ? <p className="text-sm text-muted-foreground">Each one adds {formatBytes(topUp)}.</p> : <TrafficField label="Traffic included" value={traffic} onChange={setTraffic} />}
      <label className="flex items-center gap-2 text-sm">
        <Checkbox checked={active} onCheckedChange={(v) => setActive(v === true)} />
        On sale
      </label>
    </ActionDialog>
  )
}

function TrafficDialog({ policy, ...control }: { policy: Policy } & DialogControl) {
  const [personal, setPersonal] = useState(gigabytes(policy.personal_allowance_bytes))
  const [team, setTeam] = useState(gigabytes(policy.team_allowance_bytes))
  const values = { personal_allowance_bytes: bytesOf(personal), team_allowance_bytes: bytesOf(team) }
  return (
    <ActionDialog
      {...control}
      title="Traffic without a plan"
      description="Counts from each customer’s next month."
      target="billing-policy"
      submitLabel="Save"
      valid={Object.values(values).every((v) => v !== undefined)}
      run={(h) => operatorAction("PUT", "/v1/admin/config/billing", h, { ...values, revision: policy.revision })}
    >
      <TrafficField label="Each person" value={personal} onChange={setPersonal} />
      <TrafficField label="Each team" value={team} onChange={setTeam} />
    </ActionDialog>
  )
}

const every: Record<string, string> = { month: " a month", year: " a year" }

/** What we sell and what is included. */
export function Plans() {
  const admin = useCan("admin")
  const [open, setOpen] = useState<"add" | "traffic">()
  const plans = useAllPages<Plan>("/v1/admin/billing/products", "products")
  const policy = useApiQuery<Policy>(["billing-policy"], "/v1/admin/config/billing")
  const control = { open: true, onOpenChange: () => setOpen(undefined) }
  return (
    <>
      <Panel
        title="Plans"
        action={
          admin && (
            <Button size="lg" onClick={() => setOpen("add")}>
              Add plan
            </Button>
          )
        }
      >
        {plans.isError && !plans.data ? (
          <ErrorBlock what="the plans" error={plans.error} retry={() => plans.refetch()} />
        ) : (
          <Table
            items={plans.data && [...plans.data].sort((a, b) => Number(b.active) - Number(a.active))}
            placeholders={5}
            rowKey={(p) => p.code}
            empty="No plans yet."
            actions={admin ? (p) => [{ key: "change", label: "Change", dialog: (c) => <PlanDialog {...c} plan={p} /> }] : undefined}
            columns={[
              { header: "Plan", cell: (p) => <Name title={p.display_name} below={types[p.catalog_type as keyof typeof types] ?? p.catalog_type} wrong={p.active ? undefined : "off"} /> },
              { header: "Price", className: "w-36", cell: (p) => `${formatMoney(p.unit_amount, p.currency)}${every[p.interval] ?? ""}` },
              { header: "Traffic included", className: "hidden w-40 sm:table-cell", cell: (p) => (p.bytes_amount ? `Adds ${formatBytes(p.bytes_amount)}` : included(p.allowance_bytes)) },
              { header: "State", className: "hidden w-40 md:table-cell", cell: (p) => (p.active ? p.price_verified ? <span className="text-foreground">On sale</span> : <span className="text-destructive">Price not checked</span> : "Not on sale") },
            ]}
          />
        )}
      </Panel>
      <Panel
        title="Traffic without a plan"
        info="For everyone without a plan, and for plans that name no amount of their own."
        action={
          admin &&
          policy.data && (
            <Button size="lg" variant="outline" onClick={() => setOpen("traffic")}>
              Change
            </Button>
          )
        }
      >
        {policy.isError && !policy.data ? (
          <ErrorBlock what="the included traffic" error={policy.error} retry={() => policy.refetch()} />
        ) : (
          <Table
            items={policy.data && [{ who: "Each person", bytes: policy.data.personal_allowance_bytes }, { who: "Each team", bytes: policy.data.team_allowance_bytes }]}
            placeholders={2}
            rowKey={(r) => r.who}
            empty=""
            columns={[
              { header: "Who", cell: (r) => <Name title={r.who} /> },
              { header: "Traffic a month", className: "w-40", cell: (r) => included(r.bytes) },
            ]}
          />
        )}
      </Panel>
      {open === "add" && <PlanDialog {...control} />}
      {open === "traffic" && policy.data && <TrafficDialog {...control} policy={policy.data} />}
    </>
  )
}
