"use client"

import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { TextField } from "@/components/fields"
import { Panel } from "@/components/page"
import type { DialogControl } from "@/components/row-menu"
import { operatorAction, useApiQuery, useCan, type Data, type Schemas } from "@/lib/api"
import { formatMoney } from "@/lib/figures"
import { formatBytes } from "@/lib/format"
import { useAllPages } from "@/lib/paging"

type Product = Schemas["AdminBillingProduct"]
type Policy = Data<"/v1/admin/config/billing">
type Row = { name: string; price: string; traffic?: string }

const GB = 1_000_000_000
const addons = { sso: "SSO", scim: "SCIM", sso_scim: "SSO + SCIM" }

/** What the products that sell one thing cost, a month and a year. */
function priceOf(products: Product[]): string {
  const at = (interval: string, per: string) => products.filter((p) => p.interval === interval).map((p) => `${formatMoney(p.unit_amount, p.currency)}${per}`)
  return [...at("month", " a month"), ...at("year", " a year"), ...at("one_time", "")].join(", ") || "No price yet"
}

const trafficOf = (bytes: number | null | undefined) => (bytes == null ? "None set" : formatBytes(bytes))

/** The three plans: each is one row, however many prices Stripe has for it. */
function planRows(products: Product[], policy: Policy): Row[] {
  const pro = products.filter((p) => p.catalog_type === "personal_subscription")
  const team = products.filter((p) => p.catalog_type === "team_subscription")
  return [
    { name: "Free", price: "Free", traffic: trafficOf(policy.personal_allowance_bytes) },
    { name: "Pro", price: priceOf(pro), traffic: trafficOf(pro[0]?.allowance_bytes) },
    { name: "Team", price: `${priceOf(team)}${team.length > 0 ? ", per seat" : ""}`, traffic: `${trafficOf(team[0]?.allowance_bytes)}${team.length > 0 ? " per seat" : ""}` },
  ]
}

/** What can be bought on top of a plan. */
function extraRows(products: Product[]): Row[] {
  return [
    ...Object.entries(addons).map(([addon, name]) => ({ name, price: priceOf(products.filter((p) => p.code === `addon-${addon}-${p.interval}`)) })),
    ...products.filter((p) => p.catalog_type === "top_up").map((p) => ({ name: `${formatBytes(p.bytes_amount ?? 0)} more`, price: priceOf([p]) })),
  ]
}

/** Free is sold by nobody: its traffic is a setting. */
function FreeDialog({ policy, ...control }: { policy: Policy } & DialogControl) {
  const [traffic, setTraffic] = useState(policy.personal_allowance_bytes === null ? "" : String(policy.personal_allowance_bytes / GB))
  const bytes = Math.round(Number(traffic) * GB)
  const ok = traffic.trim() !== "" && Number.isSafeInteger(bytes) && bytes >= 0
  return (
    <ActionDialog
      {...control}
      title="Change Free"
      description="Counts from each customer’s next month, and for a team whose plan ended."
      target="billing-policy"
      submitLabel="Save"
      valid={ok}
      run={(h) => operatorAction("PUT", "/v1/admin/config/billing", h, { personal_allowance_bytes: bytes, revision: policy.revision })}
    >
      <TextField label="Traffic included" value={traffic} onChange={setTraffic} inputMode="decimal" wrong={!ok} hint={ok ? "In GB a month." : "Use a number."} />
    </ActionDialog>
  )
}

const plan = { header: "Plan", cell: (r: Row) => <Name title={r.name} /> }
const price = { header: "Price", cell: (r: Row) => r.price }

/** What we sell and what is included. */
export function Plans() {
  const admin = useCan("admin")
  const products = useAllPages<Product>("/v1/admin/billing/products", "products")
  const policy = useApiQuery<Policy>(["billing-policy"], "/v1/admin/config/billing")
  const failed = [products, policy].find((q) => q.isError && !q.data)
  if (failed?.error) return <ErrorBlock what="the plans" error={failed.error} retry={() => failed.refetch()} />
  const sold = products.data?.filter((p) => p.active && p.price_verified)
  const free = policy.data
  return (
    <>
      <Panel title="Plans">
        <Table
          items={sold && free && planRows(sold, free)}
          placeholders={3}
          rowKey={(r) => r.name}
          empty="No plans."
          actions={admin && free ? (r) => (r.name === "Free" ? [{ key: "change", label: "Change", dialog: (c) => <FreeDialog {...c} policy={free} /> }] : []) : undefined}
          columns={[plan, price, { header: "Traffic included", className: "hidden w-44 sm:table-cell", cell: (r) => r.traffic }]}
        />
      </Panel>
      <Panel title="Extras">
        <Table items={sold && extraRows(sold)} placeholders={4} rowKey={(r) => r.name} empty="No extras." columns={[{ ...plan, header: "Extra" }, price]} />
      </Panel>
    </>
  )
}
