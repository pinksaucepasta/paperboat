"use client"

import { ActionDialog } from "@/components/action-dialog"
import { Name, Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { Facts, loadingFacts, Panel, type Fact } from "@/components/page"
import { Time } from "@/components/time"
import { operatorAction, type ApiError, type Schemas } from "@/lib/api"
import { allowanceName, limitNames, paymentFailed, planName, stripeUrl } from "@/lib/customers"
import { formatBytes, formatCount } from "@/lib/format"
import { useKeptRows } from "@/components/kept"
import { useCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"
import type { UseQueryResult } from "@tanstack/react-query"
import { TextSkeleton } from "@/components/skeletons"

type Entitlements = Schemas["OperatorEntitlements"]
type Grant = Schemas["OperatorEntitlementGrant"]

type Used = { label: string; used: number; limit: number | null; raised?: string; show: (n: number) => string }

/** One limit: how much is used, with a bar when there is an end to it. */
function UsedRow({ label, used, limit, raised, show }: Used) {
  const full = limit !== null && used >= limit
  return (
    <div className="flex min-h-14 flex-col justify-center gap-2 border-b border-divider py-2 text-sm">
      <div className="flex items-baseline justify-between gap-4">
        <span className="text-muted-foreground">{label}</span>
        <span className={cn("text-right tabular-nums", full && used > 0 && "text-destructive")}>
          {show(used)}
          <span className="text-muted-foreground">
            {limit === null ? ", no limit" : ` of ${show(limit)}`}
            {raised && `, ${raised}`}
          </span>
        </span>
      </div>
      {limit !== null && (
        <div
          role="meter"
          aria-label={label}
          aria-valuemin={0}
          aria-valuemax={limit}
          aria-valuenow={Math.min(used, limit)}
          className="h-1 overflow-hidden rounded-full bg-foreground/10"
        >
          <div
            className={cn("h-full rounded-full", full && used > 0 ? "bg-destructive" : "bg-primary")}
            style={{ width: `${limit ? Math.min(100, (used / limit) * 100) : 0}%` }}
          />
        </div>
      )}
    </div>
  )
}

function limitsOf(e: Entitlements): Used[] {
  const { bandwidth: b, seats } = e
  return [
    {
      label: "Traffic through our nodes",
      used: b.usage_bytes,
      limit: b.plan_bytes === null ? null : b.plan_bytes + b.granted_bytes,
      raised: b.granted_bytes > 0 ? `${formatBytes(b.granted_bytes)} given` : undefined,
      show: formatBytes,
    },
    ...(seats
      ? [
          {
            label: "Seats",
            used: seats.used,
            limit: seats.override ?? seats.bought,
            raised: seats.override === undefined ? undefined : `plan ${seats.bought}`,
            show: formatCount,
          },
        ]
      : []),
    ...e.limits
      .filter((l) => l.kind !== "viewers_per_terminal")
      .map((l) => ({
        label: limitNames[l.kind] ?? l.kind,
        used: l.used,
        limit: l.limit,
        raised: l.override === undefined ? undefined : `plan ${formatCount(l.plan)}`,
        show: formatCount,
      })),
  ]
}

/** This month's usage against what they may use. */
export function Usage({ query }: { query: UseQueryResult<Entitlements, ApiError> }) {
  const known = query.data && limitsOf(query.data)
  const length = useCount("limits", known?.length, 8)
  const [rows, heightOf] = useKeptRows<HTMLDivElement>("limits", Boolean(known))
  return (
    <Panel title="This month">
      {query.isError && !query.data ? (
        <ErrorBlock what="the usage" error={query.error} retry={() => query.refetch()} />
      ) : (
        <div ref={rows} className="grid grid-cols-1 border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          {known
            ? known.map((row) => <UsedRow key={row.label} {...row} />)
            : Array.from({ length }, (_, n) => (
                <div
                  key={n}
                  style={{ height: heightOf(n) }}
                  className="flex min-h-14 flex-col justify-center gap-2 border-b border-divider py-2"
                >
                  <div className="flex justify-between gap-4">
                    <TextSkeleton className="w-32" />
                    <TextSkeleton className="w-20" />
                  </div>
                  <div className="h-1 rounded-full bg-foreground/10" />
                </div>
              ))}
        </div>
      )}
    </Panel>
  )
}

const states: Record<string, string> = {
  active: "Active",
  trialing: "Trial",
  past_due: "Payment failed",
  unpaid: "Payment failed",
  canceled: "Ended",
  incomplete: "Not paid yet",
  free: "Free",
}
const addons: Record<string, string> = { saml: "SAML" }

/** What they pay for or were given. */
export function Plan({
  record,
  team,
}: {
  record?: { plan: string; billing?: Schemas["OperatorBilling"] }
  team?: boolean
}) {
  const billing = record?.billing
  const stripe = stripeUrl(billing?.provider_customer_id)
  const plan = record?.plan ?? ""
  // On Free the line under the name says it all.
  const nothing = !plan && !billing?.provider_customer_id && !billing?.addon
  const rows: Fact[] | undefined = record && [
    ["Plan", planName(plan)],
    Boolean(billing && (plan || paymentFailed(billing.state))) && [
      "State",
      billing?.granted ? "Given by us" : (states[billing?.state ?? ""] ?? billing?.state),
    ],
    Boolean(plan && billing?.period_end) && [
      billing?.granted || billing?.cancel_at_period_end ? "Ends" : "Renews",
      billing?.period_end && <Time key="t" iso={billing.period_end} day />,
    ],
    Boolean(team && plan) && ["Seats bought", billing?.quantity],
    Boolean(billing?.addon) && ["Add-on", addons[billing?.addon ?? ""] ?? billing?.addon],
    Boolean(billing?.provider_customer_id) && [
      "Stripe",
      stripe ? (
        <a
          key="a"
          href={stripe}
          target="_blank"
          rel="noopener noreferrer"
          className="rounded-sm underline underline-offset-4 outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
        >
          Open in Stripe
        </a>
      ) : (
        billing?.provider_customer_id
      ),
    ],
  ]
  const length = useCount("plan", rows && (nothing ? 0 : rows.filter(Boolean).length))
  if (length === 0) return null
  return (
    <Panel title="Plan">
      <Facts rows={rows ?? loadingFacts(length)} />
    </Panel>
  )
}

const amountOf = (g: Grant) =>
  g.kind === "bandwidth" ? formatBytes(g.amount) : g.kind in limitNames ? `limit ${formatCount(g.amount)}` : ""

/** What we gave them beyond their plan, by whom, why and until when; nothing when there is nothing. */
export function Allowances({
  entitlements,
  plan,
}: {
  /** Undefined while they load, null when they are not asked for or did not come. */
  entitlements?: Entitlements | null
  /** Undefined while the record loads, null without a plan. */
  plan?: { billing: Schemas["OperatorBilling"]; name: string } | null
}) {
  const running = entitlements?.grants.filter((g) => g.running) ?? []
  const given = plan?.billing.granted ? plan : undefined
  type Row = {
    key: string
    what: string
    amount: string
    why: string
    by: string
    until?: string
    end: { path: string; target: string; body: object }
  }
  const rows: Row[] = [
    ...(given
      ? [
          {
            key: "plan",
            what: `${planName(given.billing.product_code)} plan`,
            amount: "",
            why: "",
            by: "",
            until: given.billing.period_end,
            end: {
              path: `/v1/admin/billing/workspaces/${encodeURIComponent(given.billing.workspace_id)}/revoke`,
              target: given.billing.workspace_id,
              body: { revision: given.billing.revision },
            },
          },
        ]
      : []),
    ...running.map((g) => ({
      key: g.id,
      what: allowanceName(g.kind),
      amount: amountOf(g),
      why: g.reason,
      by: g.created_by,
      until: g.ends_at,
      end: {
        path: `/v1/admin/billing/workspaces/${encodeURIComponent(g.workspace_id)}/entitlements/revoke`,
        target: g.workspace_id,
        body: { grant_id: g.id },
      },
    })),
  ]
  // Neither answer without the other: a list that grows would push the page twice.
  const known = plan !== undefined && entitlements !== undefined
  const length = useCount("given", known ? rows.length : undefined)
  if ((known ? rows.length : length) === 0) return null
  return (
    <Panel title="Given by us">
      <Table
        items={known ? rows : undefined}
        placeholders={length}
        rowKey={(r) => r.key}
        empty=""
        columns={[
          { header: "What", cell: (r) => <Name title={[r.what, r.amount].filter(Boolean).join(", ")} /> },
          { header: "Why", className: "hidden w-1/4 lg:table-cell", cell: (r) => r.why },
          { header: "By", className: "hidden w-1/4 md:table-cell", cell: (r) => r.by || "See History" },
          {
            header: "Until",
            className: "w-36 xl:w-[15%]",
            cell: (r) => (r.until ? <Time iso={r.until} day /> : "Taken back"),
          },
        ]}
        actions={(r) => [
          {
            key: "end",
            label: "Take back",
            destructive: true,
            dialog: (c) => (
              <ActionDialog
                {...c}
                title={`Take back ${r.what.toLowerCase()}?`}
                description="It ends now. You can give it again."
                target={r.end.target}
                destructive
                reason
                submitLabel="Take back"
                pendingLabel="Taking back…"
                run={(h) => operatorAction("POST", r.end.path, h, r.end.body)}
              />
            ),
          },
        ]}
      />
    </Panel>
  )
}
