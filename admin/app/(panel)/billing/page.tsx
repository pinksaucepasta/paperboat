"use client"

import { useMemo } from "react"
import { BillingPolicy, OperationActions, ProductEditor } from "@/components/billing-actions"
import { DataTable } from "@/components/data-table"
import { RecordLink, teamHref, userHref, workspaceHref } from "@/components/links"
import { ListToolbar } from "@/components/list-toolbar"
import { Page, Panel, Tabbed } from "@/components/page"
import { Time } from "@/components/time"
import { Mono, StatusBadge } from "@/components/values"
import { useOperator, type Data } from "@/lib/api"
import { formatMoney } from "@/lib/figures"
import { useCursorList } from "@/lib/paging"
import { useTab, useUrlParam } from "@/lib/url-state"

const billingStates: [string, string][] = ["free", "active", "past_due", "unpaid", "canceled", "paused", "incomplete"].map((s) => [s, s[0].toUpperCase() + s.slice(1).replace("_", " ")])

export default function BillingPage() {
  const [view, setView] = useTab(["workspaces", "operations", "products"])
  return (
    <Page title="Billing">
      <Tabbed label="Billing" value={view} onChange={setView} tabs={[["workspaces", "Workspaces"], ["operations", "Operations"], ["products", "Plans"]]}>
        {view === "workspaces" && <Workspaces />}
        {view === "operations" && <Operations />}
        {view === "products" && <Products />}
      </Tabbed>
    </Page>
  )
}

function Workspaces() {
  const [state, setState] = useUrlParam("state")
  const [highlight] = useUrlParam("workspace")
  const filters = useMemo(() => ({ state }), [state])
  const list = useCursorList<Data<"/v1/admin/billing/workspaces">>("/v1/admin/billing/workspaces", filters)
  const ownerHref = (w: { scope: string; scope_id: string }) => (w.scope === "team" ? teamHref(w.scope_id) : userHref(w.scope_id))
  return (
    <div className="flex flex-col gap-3">
      <ListToolbar filters={[{ key: "state", label: "State", value: state, onChange: (v) => setState(v ?? ""), options: Object.fromEntries(billingStates) }]} />
      <DataTable
        what="billing workspaces"
        list={list}
        rows={(d) => d.workspaces}
        rowKey={(w) => w.id}
        rowHref={ownerHref}
        empty="No workspaces match."
        columns={[
          {
            header: "Customer",
            cell: (w) => (
              <span className={w.id === highlight ? "rounded-sm bg-brand/10 px-1 py-0.5" : undefined}>
                <RecordLink mono href={ownerHref(w)}>{w.scope_id}</RecordLink>
              </span>
            ),
          },
          { header: "Kind", className: "hidden sm:table-cell", cell: (w) => (w.scope === "team" ? "Team" : "Personal") },
          { header: "Workspace", className: "hidden lg:table-cell", cell: (w) => <Mono>{w.id}</Mono> },
          { header: "Plan", cell: (w) => w.product_code ?? "—" },
          { header: "State", cell: (w) => <StatusBadge state={w.state} /> },
          { header: "Seats", cell: (w) => w.quantity, className: "hidden md:table-cell text-right tabular-nums" },
          { header: "Add-on", className: "hidden md:table-cell", cell: (w) => w.addon?.replaceAll("_", " and ").toUpperCase().replace(" AND ", " and ") ?? "—" },
          { header: "Renews", className: "hidden md:table-cell", cell: (w) => (w.period_end ? <Time iso={w.period_end} /> : "—") },
        ]}
      />
    </div>
  )
}

function Operations() {
  const [state, setState] = useUrlParam("state")
  const filters = useMemo(() => ({ state }), [state])
  const list = useCursorList<Data<"/v1/admin/billing/workspace-operations">>("/v1/admin/billing/workspace-operations", filters)
  return (
    <div className="flex flex-col gap-3">
      <ListToolbar filters={[{ key: "state", label: "State", value: state, onChange: (v) => setState(v ?? ""), options: { pending: "Pending", succeeded: "Succeeded", failed: "Failed", uncertain: "Uncertain" } }]} />
      <DataTable
        what="billing operations"
        list={list}
        rows={(d) => d.operations}
        rowKey={(o) => o.id}
        empty="No operations match."
        columns={[
          { header: "Operation", cell: (o) => <Mono>{o.id}</Mono> },
          { header: "Kind", className: "hidden sm:table-cell", cell: (o) => o.kind.replaceAll("_", " ") },
          { header: "Workspace", className: "hidden md:table-cell", cell: (o) => <RecordLink mono href={workspaceHref(o.workspace_id)}>{o.workspace_id}</RecordLink> },
          { header: "State", cell: (o) => <StatusBadge state={o.state} /> },
          { header: "Updated", className: "hidden sm:table-cell", cell: (o) => <Time iso={o.updated_at} relative /> },
          { header: "", cell: (o) => <OperationActions id={o.id} state={o.state} /> },
        ]}
      />
    </div>
  )
}

function Products() {
  const filters = useMemo(() => ({}), [])
  const list = useCursorList<Data<"/v1/admin/billing/products">>("/v1/admin/billing/products", filters)
  const admin = useOperator()?.role === "admin"
  return (
    <div className="flex flex-col gap-8">
      <BillingPolicy />
      <Panel title="Plans" action={admin ? <ProductEditor /> : undefined}>
        <DataTable
          what="plans and prices"
          list={list}
          rows={(d) => d.products}
          rowKey={(p) => p.code}
          empty="No plans yet."
          columns={[
            { header: "Code", cell: (p) => <Mono>{p.code}</Mono> },
            { header: "Name", className: "hidden md:table-cell", cell: (p) => p.display_name },
            { header: "Type", className: "hidden lg:table-cell", cell: (p) => <span className="inline-block first-letter:uppercase">{p.catalog_type.replaceAll("_", " ")}</span> },
            { header: "Price", cell: (p) => `${formatMoney(p.unit_amount, p.currency)}${p.interval ? ` / ${p.interval}` : ""}` },
            { header: "State", cell: (p) => <StatusBadge state={p.active ? "active" : "inactive"} /> },
            { header: "Price checked", className: "hidden md:table-cell", cell: (p) => (p.price_verified ? "Yes" : "No") },
            { header: "", className: "text-right", cell: (p) => (admin ? <ProductEditor key={`${p.code}-${p.version}`} product={p} /> : null) },
          ]}
        />
      </Panel>
    </div>
  )
}
