"use client"

import { CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useEffect, useRef, useState } from "react"
import { ApiError, idempotencyKey, useApiQuery, useWorkspace, type Workspace } from "@/lib/api"
import {
  billingProductsQuery,
  allowanceWindow,
  formatAllowance,
  planEnded,
  billingQuery,
  formatPrice,
  openPortal,
  startCheckout,
  type BillingInterval,
  type BillingProduct,
  type BillingWorkspace,
  formatLimit,
  comparePlans,
} from "@/lib/billing"
import { Addons } from "@/components/billing/billing-addon"
import { PlanActions, Seats, TopUps } from "@/components/billing/billing-sections"
import { Row, Section } from "@/components/section"
import { useTrack } from "@/lib/analytics"
import { InfoTip } from "@/components/info-tip"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { PurchaseTerms, usePurchaseTerms } from "@/components/billing/purchase-terms"
import { useTimeFormat } from "@/lib/use-time-format"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

const intervals: Record<BillingInterval, string> = { month: "Monthly", year: "Yearly" }
/** How long the page waits for Stripe's webhook to activate a plan after Checkout returns. */
const confirmFor = 60_000

export function BillingPage() {
  const time = useTimeFormat()
  const workspace = useWorkspace()
  const billing = useApiQuery(billingQuery(workspace))
  const confirming = useConfirmingCheckout(workspace, billing.data)
  const subscribed = Boolean(billing.data?.product_code) && !planEnded(billing.data!, time.now)
  const offered = Boolean(billing.data) && (!subscribed || Boolean(billing.data?.granted)) && !confirming
  const products = useApiQuery({ ...billingProductsQuery(workspace), enabled: Boolean(workspace) && offered })
  // The plans table shows this plan's limits beside the new plan's, so the Plan section leaves them to it.
  const compared = offered && !products.isError && (!products.data || products.data.some((product) => product.price_verified))

  // The clock is 0 until the page has hydrated. Whether a plan has ended depends on it (an ended grant), and so does the return
  // from Checkout, so until then the page shows no plan at all rather than one it may have to take back.
  if (!workspace || billing.isPending || !time.now) return <BillingSkeleton />
  if (billing.isError) return <LoadError what="billing" error={billing.error} retry={() => billing.refetch()} />
  return (
    <div className="flex flex-col gap-10">
      <Plan workspace={workspace} billing={billing.data} confirming={confirming} compared={compared} />
      {offered && <Plans workspace={workspace} billing={billing.data} products={products} />}
      {subscribed && workspace.kind === "team" && <Seats workspace={workspace} billing={billing.data} />}
      {subscribed && workspace.kind === "team" && <Addons workspace={workspace} billing={billing.data} />}
      <TopUps workspace={workspace} billing={billing.data} />
    </div>
  )
}

/**
 * After Checkout returns to `?checkout=done`, the plan activates when Stripe's webhook lands, a
 * few seconds later. Until then the page polls and says so; it gives up after a minute.
 */
function useConfirmingCheckout(workspace: Workspace | undefined, billing: BillingWorkspace | undefined) {
  const queryClient = useQueryClient()
  // Read once on the first client render; nothing shows before hydration (the plan is loading).
  const [since, setSince] = useState(() =>
    typeof window !== "undefined" && new URL(window.location.href).searchParams.get("checkout") === "done"
      ? // eslint-disable-next-line no-restricted-syntax -- browser only (window check); nothing renders from it before hydration
        Date.now()
      : null,
  )
  useEffect(() => {
    const url = new URL(window.location.href)
    if (!url.searchParams.has("checkout")) return
    url.searchParams.delete("checkout")
    window.history.replaceState(null, "", url)
  }, [])
  // A granted workspace has its plan already: the payment is confirmed once the grant has gone.
  const active = since !== null && (!billing?.product_code || Boolean(billing.granted))
  const track = useTrack()
  const product = billing?.product_code
  const waited = useRef(false)
  useEffect(() => {
    // Counted when the server shows the plan after the page waited for it; a top-up on an existing plan is not.
    if (active && billing) waited.current = true
    else if (waited.current && product) {
      waited.current = false
      track("checkout_completed", { workspace_kind: workspace?.kind ?? "personal", product })
    }
  }, [active, billing, product, workspace?.kind, track])
  useEffect(() => {
    if (!active || !workspace) return
    const timer = setInterval(() => {
      // eslint-disable-next-line no-restricted-syntax -- in an interval, not during render
      if (Date.now() - since! > confirmFor) return setSince(null)
      void queryClient.invalidateQueries({ queryKey: billingQuery(workspace).queryKey })
    }, 2000)
    return () => clearInterval(timer)
  }, [active, since, workspace, queryClient])
  return active
}

function Plan({
  workspace,
  billing,
  confirming,
  compared,
}: {
  workspace: Workspace
  billing: BillingWorkspace
  confirming: boolean
  compared: boolean
}) {
  const portal = useMutation({
    mutationFn: () => openPortal(workspace, idempotencyKey()),
    onSuccess: (url) => window.location.assign(url),
  })
  const time = useTimeFormat()
  // Stripe keeps retrying a failed renewal; paid features last until `paid_benefits_until`.
  const failed = ["past_due", "unpaid", "suspended"].includes(billing.state)
  const benefits = billing.paid_benefits_until
  // Yearly plans renew once a year but their bandwidth resets monthly.
  const resets = allowanceWindow(billing).end
  const end = billing.period_end && time.date(billing.period_end, "date")
  // A support grant has no Stripe subscription, so there is nothing to manage in Stripe until the customer subscribes.
  const grantEnd = billing.granted && billing.granted_until && time.date(billing.granted_until, "date")
  const ended = planEnded(billing, time.now)
  const manage = billing.product_code && billing.can_manage && !billing.granted && !ended && (
    <Button variant="outline" size="lg" disabled={portal.isPending} onClick={() => portal.mutate()}>
      {portal.isPending && <CircleNotchIcon className="animate-spin" />}
      Manage billing
    </Button>
  )
  return (
    <Section title="Plan" action={manage}>
      <Row label="Plan">
        {confirming ? (
          <span className="flex items-center gap-1.5 text-muted-foreground">
            <CircleNotchIcon className="size-3.5 animate-spin" /> Confirming payment…
          </span>
        ) : ended ? (
          "Free"
        ) : billing.product && billing.granted ? (
          `${planName(billing.product)} · Granted`
        ) : billing.product ? (
          `${planName(billing.product)} · ${formatPrice(billing.product)}/${billing.product.interval}`
        ) : // A plan granted outside the catalog (test data) has a code but no price or name.
        billing.product_code ? (
          codeName(billing.product_code)
        ) : (
          "Free"
        )}
      </Row>
      {failed ? (
        <div className="flex items-center justify-between gap-6 border-b border-divider py-3 text-sm">
          <span className="text-destructive">
            {benefits && time.now && Date.parse(benefits) > time.now
              ? `Payment failed. Paid features stay until ${time.date(benefits, "date")}.`
              : "Payment failed. Paid features are paused until payment succeeds."}
          </span>
          {billing.can_manage && (
            <Button disabled={portal.isPending} onClick={() => portal.mutate()}>
              Update payment method
            </Button>
          )}
        </div>
      ) : (
        stateLabel(billing.state) && <Row label="Status">{stateLabel(billing.state)}</Row>
      )}
      {ended && end && <Row label="Plan ended">{end}</Row>}
      {grantEnd && <Row label="Granted until">{grantEnd}</Row>}
      {end && !billing.granted && !ended && (
        <Row label={billing.cancel_at_period_end ? "Ends" : billing.product_code ? "Renews" : "Bandwidth resets"}>
          {end}
        </Row>
      )}
      {resets && resets !== billing.period_end && billing.product_code && (
        <Row label="Bandwidth resets">{time.date(resets, "date")}</Row>
      )}
      {!compared && (
        <Row label="Traffic included">
          {formatAllowance(billing)}
          {billing.allowance_bytes !== null && (
            <span className="block text-xs text-wrap text-muted-foreground">Monthly, direct connections free</span>
          )}
        </Row>
      )}
      {!compared && billing.limits && (
        <>
          <Row label="Machines">{formatLimit(billing.limits.machines)}</Row>
          <Row label="Previews & tunnels">{formatLimit(billing.limits.publications)}</Row>
          <Row label="Browser terminals">{formatLimit(billing.limits.browser_terminals)}</Row>
          <Row label="Public TCP tunnels">{formatLimit(billing.limits.public_tcp)}</Row>
          <Row label="Public UDP tunnels">{formatLimit(billing.limits.public_udp)}</Row>
        </>
      )}
      {!ended && <PlanActions workspace={workspace} billing={billing} />}
      {portal.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={portal.error} />
        </p>
      )}
    </Section>
  )
}

/** The plans this workspace can buy, monthly or yearly, beside the one it has; each goes straight to Checkout. */
function Plans({
  workspace,
  billing,
  products,
}: {
  workspace: Workspace
  billing: BillingWorkspace
  products: { data?: BillingProduct[]; isPending: boolean; isError: boolean; error: Error | null; refetch: () => unknown }
}) {
  const subscribe = billing.granted
  const [interval, setPeriod] = useShellState<BillingInterval>("billing/billing-page.tsx:interval", "month")
  const terms = usePurchaseTerms()
  const loading = <Skeleton className="h-96 w-full" />
  if (products.isPending) return loading
  if (products.isError || !products.data)
    return <LoadError what="the plans" error={products.error} retry={() => products.refetch()} instead={loading} />
  const verified = products.data.filter((product) => product.price_verified)
  const offer = verified.find((product) => product.interval === interval && product.catalog_type.endsWith("_subscription"))
  if (!products.data.length) return null
  return (
    <Section
      title={subscribe ? "Subscribe" : "Upgrade"}
      action={
        <ToggleGroup
          value={[interval]}
          onValueChange={(next) => next[0] && setPeriod(next[0] as BillingInterval)}
          variant="outline"
          spacing={0}
        >
          {Object.entries(intervals).map(([value, label]) => (
            <ToggleGroupItem key={value} value={value}>
              {label}
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
      }
    >
      {offer && (
        <PlanTable
          key={offer.code}
          workspace={workspace}
          billing={billing}
          product={offer}
          terms={terms}
          verb={subscribe ? "Subscribe" : "Upgrade"}
        />
      )}
      {billing.can_manage ? (
        <div className="border-t border-divider">
          <PurchaseTerms>Renews until you cancel.</PurchaseTerms>
        </div>
      ) : (
        <p className="py-2 text-sm text-muted-foreground">Only the workspace owner can change billing.</p>
      )}
      {workspace.kind === "personal" && (
        <div className="flex items-center justify-between gap-6 border-t border-divider py-3 text-sm">
          <span>
            <span className="font-medium">Teams</span>
            <span className="ml-3 text-muted-foreground">Share machines, billed per seat</span>
          </span>
          <Button variant="outline" nativeButton={false} render={<Link href="/team?create=1" />}>
            Create team
          </Button>
        </div>
      )}
    </Section>
  )
}

function PlanTable({
  workspace,
  billing,
  product,
  terms,
  verb,
}: {
  workspace: Workspace
  billing: BillingWorkspace
  product: BillingProduct
  terms: string | undefined
  verb: string
}) {
  const time = useTimeFormat()
  const queryClient = useQueryClient()
  // One key per purchase attempt. A 503 "outcome unknown" keeps it so a retry cannot buy twice;
  // any definite answer starts a fresh attempt.
  const [key, setKey] = useState(idempotencyKey)
  const checkout = useMutation({
    mutationFn: () => startCheckout(workspace, product, key, terms!),
    onSuccess: (url) => window.location.assign(url),
    onError: (error) => {
      if (error instanceof ApiError && error.code === "provider_outcome_unknown") return
      setKey(idempotencyKey())
      if (error instanceof ApiError && error.code === "product_changed")
        void queryClient.invalidateQueries({ queryKey: billingProductsQuery(workspace).queryKey })
      if (error instanceof ApiError && error.code === "subscription_exists")
        void queryClient.invalidateQueries({ queryKey: billingQuery(workspace).queryKey })
    },
  })
  const current = billing.product && !planEnded(billing, time.now) ? planName(billing.product) : "Free"
  return (
    <>
      <table className="w-full table-fixed text-sm">
        <thead>
          <tr className="border-b border-divider text-left align-top">
            <td className="w-[36%] md:w-[40%]" />
            <th scope="col" className="py-3 pr-3 font-medium">
              {current}
              <span className="block font-normal text-muted-foreground">Current plan</span>
            </th>
            <th scope="col" className="py-3 font-medium">
              <span className="flex flex-wrap items-center justify-between gap-2">
                <span>
                  {planName(product)}
                  <span className="block font-normal text-muted-foreground">
                    {formatPrice(product)}/{product.interval}
                    {workspace.kind === "team" ? " per seat" : ""}
                  </span>
                </span>
                <Button disabled={!billing.can_manage || !terms || checkout.isPending} onClick={() => checkout.mutate()}>
                  {checkout.isPending && <CircleNotchIcon className="animate-spin" />}
                  {checkout.isError && (checkout.error as ApiError).code === "provider_outcome_unknown" ? "Try again" : verb}
                </Button>
              </span>
            </th>
          </tr>
        </thead>
        <tbody className="divide-y divide-divider">
          {comparePlans(billing, product).map(({ label, now, next }) => (
            <tr key={label} className="align-top">
              <th scope="row" className="py-2 pr-3 text-left font-normal text-muted-foreground">
                <span>{label}</span>
                {label === "Traffic included" && (
                  <span className="ml-1.5 inline-flex align-middle">
                    <InfoTip label="About the traffic included">Counted each month. Direct connections are free.</InfoTip>
                  </span>
                )}
              </th>
              <td className="py-2 pr-3 text-muted-foreground tabular-nums">{now}</td>
              <td className="py-2 tabular-nums">{next}</td>
            </tr>
          ))}
        </tbody>
      </table>
      {checkout.isError && (
        <p className="border-t border-divider py-2 text-sm text-destructive">
          <ErrorMessage error={checkout.error} />
        </p>
      )}
    </>
  )
}

/** "Paperboat Pro (month)" → "Pro": the interval has its own toggle and the brand is implied. */
function planName(product: BillingProduct) {
  return product.name.replace(/^Paperboat\s+/, "").replace(/\s*\((month|year)\)$/, "")
}

/** "team-pro" → "Team Pro": the name of a plan the catalog has no display name for. */
function codeName(code: string) {
  return code
    .split(/[-_]/)
    .map((word) => word.charAt(0).toUpperCase() + word.slice(1))
    .join(" ")
}

/** The subscription's state in plain words; a state this console doesn't know shows no Status row. */
function stateLabel(state: string): string | undefined {
  const labels: Record<string, string> = {
    canceled: "Canceled",
    incomplete: "Payment incomplete",
    incomplete_expired: "Payment didn’t go through",
    past_due: "Payment overdue",
    unpaid: "Payment overdue",
    pending: "Payment processing",
  }
  return labels[state]
}

/**
 * The plan page before billing is known (the prerendered shell): its headings, row labels and
 * buttons as a subscribed plan shows them, with placeholders where the plan's own values go.
 */
function BillingSkeleton() {
  const value = (width: string) => <Skeleton className={`my-[4px] ml-auto h-3 ${width}`} />
  const button = (width: string) => <Skeleton className={`ml-auto h-7 ${width}`} />
  return (
    <div className="flex flex-col gap-10">
      <Section title="Plan" action={<Skeleton className="h-8 w-28" />}>
        {[
          "Plan",
          "Renews",
          "Traffic included",
          "Machines",
          "Previews & tunnels",
          "Browser terminals",
          "Public TCP tunnels",
          "Public UDP tunnels",
        ].map((label) => (
          <Row key={label} label={label}>
            {value("w-24")}
            {label === "Traffic included" && <Skeleton className="my-1 ml-auto h-2.5 w-64 max-w-full" />}
          </Row>
        ))}
        <Row label="Billing period">{button("w-40")}</Row>
        <Row label="Cancel">{button("w-24")}</Row>
      </Section>
      <Section title="Add bandwidth">
        <div className="flex min-h-14 items-center justify-between gap-x-6 border-b border-divider py-2 text-sm">
          <span className="flex items-center gap-2">
            <Skeleton className="size-6" />
            <Skeleton className="h-7 w-24" />
            <span className="text-muted-foreground">GB</span>
            <Skeleton className="size-6" />
          </span>
          <span className="flex items-center gap-3">
            <Skeleton className="h-3 w-8" />
            <Skeleton className="h-7 w-12" />
          </span>
        </div>
        {/* A div: a skeleton is a div, and one inside a <p> is invalid HTML (a hydration error now that this renders on the server). */}
        <div className="py-2 text-xs text-muted-foreground">
          Adds to this billing period. Unused bandwidth ends when your plan renews on{" "}
          <Skeleton className="inline-block h-3 w-20 align-middle" />.
        </div>
      </Section>
    </div>
  )
}
