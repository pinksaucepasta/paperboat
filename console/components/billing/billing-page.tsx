"use client"

import { PlusIcon, CheckIcon, CircleNotchIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { useEffect, useRef, useState } from "react"
import { ApiError, idempotencyKey, useApiQuery, useWorkspace, type Workspace } from "@/lib/api"
import { replaceParams } from "@/lib/replace-params"
import {
  billingProductsQuery,
  isCheckoutPending,
  yearlySaving,
  allowanceWindow,
  formatAllowance,
  planEnded,
  renewalPaymentStatus,
  billingQuery,
  formatPrice,
  openPortal,
  startCheckout,
  type BillingInterval,
  type BillingProduct,
  type BillingWorkspace,
  formatLimit,
  currentPlanRows,
  planLabels,
  productRows,
} from "@/lib/billing"
import { Addons } from "@/components/billing/billing-addon"
import { PlanActions, Seats, TopUps } from "@/components/billing/billing-sections"
import { Row, Section, SectionHeading } from "@/components/section"
import { useTrack } from "@/lib/analytics"
import { InfoTip } from "@/components/info-tip"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"
import { confirmFor, PaymentConfirming, PaymentLate } from "@/components/billing/payment-pending"
import { PurchaseTerms, usePurchaseTerms } from "@/components/billing/purchase-terms"
import { YearlyLabel } from "@/components/billing/yearly-label"
import { KeptPart, KeptWidth } from "@/components/kept"
import { SentenceSkeleton } from "@/components/skeletons"
import { useTimeFormat } from "@/lib/use-time-format"
import { ErrorMessage } from "@/components/error-reference"
import { ListOrEmpty } from "@/components/list-or-empty"
import { useLastCount } from "@/lib/last-count"
import { useShellState } from "@/lib/use-shell-state"

const intervals: Record<BillingInterval, string> = { month: "Monthly", year: "Yearly" }
/** How long the page waits for Stripe's webhook to activate a plan after Checkout returns. */

export function BillingPage() {
  const time = useTimeFormat()
  const workspace = useWorkspace()
  // Read once on the first client render; nothing shows before hydration (the plan is loading).
  const [since] = useState(() =>
    typeof window !== "undefined" && new URL(window.location.href).searchParams.get("checkout") === "done"
      ? // eslint-disable-next-line no-restricted-syntax -- browser only (window check); nothing renders from it before hydration
        Date.now()
      : null,
  )
  const [late, setLate] = useState(false)
  const billing = useApiQuery({
    ...billingQuery(workspace),
    // Keep polling slowly after the first minute until the plan arrives; React Query pauses in hidden tabs.
    refetchInterval: ({ state }) => (isCheckoutPending(since, state.data) ? (late ? 15_000 : 2_000) : false),
  })
  const checkout = useConfirmingCheckout(workspace, billing.data, since, late, setLate)
  const subscribed = Boolean(billing.data?.product_code) && !planEnded(billing.data!, time.now)
  // Whether there was a plan last time: a paid workspace loads as its plan, any other as Free and what it can buy.
  const paidKey = "billing-paid:{workspace}"
  useLastCount(paidKey, billing.data && time.now ? Number(subscribed && !billing.data.granted) : undefined)
  const offered =
    Boolean(billing.data) && (!subscribed || Boolean(billing.data?.granted)) && !checkout.confirming && !checkout.late
  const products = useApiQuery({ ...billingProductsQuery(workspace), enabled: Boolean(workspace) && offered })
  // The Free card shows what Free has and what is used of it, so the Plan section leaves those rows to it.
  const compared =
    offered &&
    !subscribed &&
    !products.isError &&
    (!products.data || products.data.some((product) => product.price_verified))

  // The clock is 0 until the page has hydrated. Whether a plan has ended depends on it (an ended grant), and so does the return
  // from Checkout, so until then the page shows no plan at all rather than one it may have to take back.
  if (!workspace || billing.isPending || !time.now)
    return (
      <ListOrEmpty name={paidKey} isEmpty={undefined} empty={<BillingSkeleton />}>
        <FreeSkeleton team={workspace?.kind === "team"} />
      </ListOrEmpty>
    )
  if (billing.isError) return <LoadError what="billing" error={billing.error} retry={() => billing.refetch()} />
  return (
    <div className="flex flex-col gap-10">
      <Plan workspace={workspace} billing={billing.data} confirming={checkout.confirming} compared={compared} />
      {checkout.late && (
        <div className="-mt-6">
          <PaymentLate onRefresh={checkout.refresh} />
        </div>
      )}
      {subscribed && !offered && !billing.data.can_manage && (
        <p className="-mt-6 text-sm text-muted-foreground">Only the owner and billing admins can change the plan.</p>
      )}
      {offered && <Plans workspace={workspace} billing={billing.data} products={products} />}
      <KeptPart name="team" className="gap-10">
        {subscribed && workspace.kind === "team" && (
          <>
            <Seats workspace={workspace} billing={billing.data} />
            <Addons workspace={workspace} billing={billing.data} />
          </>
        )}
      </KeptPart>
      <TopUps workspace={workspace} billing={billing.data} />
    </div>
  )
}

/**
 * After Checkout returns to `?checkout=done`, the plan activates when Stripe's webhook lands, a
 * few seconds later. Until then the page polls every 2 s and says so; after a minute it marks the
 * payment as still unconfirmed and keeps a slower 15 s poll until the plan arrives.
 */
function useConfirmingCheckout(
  workspace: Workspace | undefined,
  billing: BillingWorkspace | undefined,
  since: number | null,
  late: boolean,
  setLate: (next: boolean) => void,
) {
  const queryClient = useQueryClient()
  useEffect(() => {
    if (new URLSearchParams(window.location.search).has("checkout"))
      replaceParams((params) => params.delete("checkout"))
  }, [])
  // A granted workspace has its plan already: the payment is confirmed once the grant has gone.
  const active = isCheckoutPending(since, billing)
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
  const refresh = () => {
    if (workspace) void queryClient.invalidateQueries({ queryKey: billingQuery(workspace).queryKey })
  }
  useEffect(() => {
    if (!active || late) return
    const timer = setTimeout(() => setLate(true), confirmFor)
    return () => clearTimeout(timer)
  }, [active, late, setLate])
  return { confirming: active && !late, late: active && late, refresh }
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
  const payment = renewalPaymentStatus(workspace, billing, time.now, (iso) => time.date(iso, "date"))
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
          <PaymentConfirming />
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
      {payment.state === "grace" || payment.state === "paused" ? (
        <div className="flex items-center justify-between gap-6 border-b border-divider py-2.5 text-sm">
          <span className="text-destructive">{payment.message}</span>
          {billing.can_manage && (
            <Button disabled={portal.isPending} onClick={() => portal.mutate()}>
              Update payment method
            </Button>
          )}
        </div>
      ) : payment.state === "ok" ? (
        stateLabel(billing.state) && <Row label="Status">{stateLabel(billing.state)}</Row>
      ) : null}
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
      {!compared && <Row label="Traffic included">{formatAllowance(billing)}</Row>}
      {!compared && billing.limits && (
        <>
          <Row label="Machines">{formatLimit(billing.limits.machines)}</Row>
          <Row label="Tunnels" tip={<TunnelsTip />}>
            {formatLimit(billing.limits.publications)}
          </Row>
          <Row label="Browser terminals">{formatLimit(billing.limits.browser_terminals)}</Row>
          <Row label="TCP and UDP tunnels">{formatLimit(billing.limits.raw_tunnels)}</Row>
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

const TunnelsTip = () => <InfoTip label="About tunnels">Each extra name on our domain counts as one.</InfoTip>

/** What each plan is for beyond its limits; the marketing site's cards say the same (marketing/src/components/Plans.astro). */
const extras: Record<"free" | "personal_subscription" | "team_subscription", string[]> = {
  free: ["Terminals, SSH, files and ENV", "Links open for people you add"],
  personal_subscription: ["Links open for everyone", "Extra bandwidth when you need it"],
  team_subscription: ["Members, roles and shared machines", "Company sign-in and directory sync"],
}

/** The plans as cards, monthly or yearly: the one the workspace has, and those it can move to. */
function Plans({
  workspace,
  billing,
  products,
}: {
  workspace: Workspace
  billing: BillingWorkspace
  products: {
    data?: BillingProduct[]
    isPending: boolean
    isError: boolean
    error: Error | null
    refetch: () => unknown
  }
}) {
  const time = useTimeFormat()
  const subscribe = billing.granted
  const [interval, intervalToggle] = usePlanInterval(
    yearlySaving(products.data, workspace.kind === "team" ? "team_subscription" : "personal_subscription"),
  )
  const terms = usePurchaseTerms()
  const loading = <PlansSkeleton team={workspace.kind === "team"} billing={billing} />
  if (products.isPending) return loading
  if (products.isError || !products.data)
    return <LoadError what="the plans" error={products.error} retry={() => products.refetch()} instead={loading} />
  if (!products.data.length) return null
  const offer = (type: string) =>
    products.data?.find((p) => p.catalog_type === type && p.interval === interval && p.price_verified)
  const pro = workspace.kind === "personal" ? offer("personal_subscription") : undefined
  const team = offer("team_subscription")
  const free = !billing.product_code || planEnded(billing, time.now)
  return (
    <section className="flex flex-col gap-4">
      <SectionHeading title={subscribe ? "Subscribe" : "Plans"} action={intervalToggle} />
      <div className={cardGrid}>
        {free && (
          <PlanCard name="Free" price="$0" per="forever" rows={currentPlanRows(billing)} extras={extras.free}>
            <Button variant="outline" size="lg" className="w-full" disabled>
              Current plan
            </Button>
          </PlanCard>
        )}
        {[pro, workspace.kind === "team" ? team : undefined].map(
          (product) =>
            product && (
              <PlanCard key={product.code} {...productCard(product)}>
                {billing.can_manage && (
                  <Buy
                    workspace={workspace}
                    product={product}
                    terms={terms}
                    verb={subscribe ? "Subscribe" : "Upgrade"}
                  />
                )}
              </PlanCard>
            ),
        )}
        {workspace.kind === "personal" && team && (
          <PlanCard {...productCard(team)}>
            <Button
              size="lg"
              variant="outline"
              className="w-full"
              nativeButton={false}
              render={<Link href="/team?create=1" />}
            >
              <PlusIcon data-icon="inline-start" />
              Create team
            </Button>
          </PlanCard>
        )}
      </div>
      {billing.can_manage ? (
        <PurchaseTerms>Renews until you cancel.</PurchaseTerms>
      ) : (
        <p className="py-2 text-sm text-muted-foreground">Only the owner and billing admins can change the plan.</p>
      )}
    </section>
  )
}

const cardGrid = "grid gap-3 lg:auto-cols-fr lg:grid-flow-col"

/** One plan: name and price, its limits in the same rows as the others, what it adds, and its action at the bottom. */
function PlanCard({
  name,
  price,
  per,
  rows,
  extras: adds,
  children,
}: {
  name: string
  price: React.ReactNode
  per: string
  rows: { label: string; value: React.ReactNode }[]
  extras: string[]
  children: React.ReactNode
}) {
  return (
    <article aria-label={name} className="flex flex-col gap-4 rounded-lg bg-surface p-4 text-sm">
      <div className="flex flex-col gap-1">
        <h3 className="font-medium">{name}</h3>
        {/* A div: the price may be a skeleton, which is one, and a <div> inside a <p> is a hydration error. */}
        <div className="flex h-8 items-baseline gap-1.5">
          <div className="text-2xl font-semibold tracking-tight">{price}</div>
          <span className="text-muted-foreground">{per}</span>
        </div>
      </div>
      <dl className="divide-y divide-divider border-y border-divider">
        {rows.map(({ label, value }) => (
          <div key={label} className="flex justify-between gap-3 py-2">
            <dt className="flex items-center gap-1.5 text-muted-foreground">
              <span>{label}</span>
              {label === "Traffic included" && (
                <InfoTip label="About the traffic included">
                  Traffic through our edges and relays. Direct connections are free.
                </InfoTip>
              )}
              {label === "Tunnels" && <TunnelsTip />}
            </dt>
            <dd className="text-right tabular-nums">{value}</dd>
          </div>
        ))}
      </dl>
      <ul className="flex flex-col gap-1.5">
        {adds.map((line) => (
          <li key={line} className="flex items-center gap-2">
            <CheckIcon aria-hidden className="size-4 shrink-0 text-primary" /> {line}
          </li>
        ))}
      </ul>
      <div className="mt-auto">{children}</div>
    </article>
  )
}

const productCard = (product: BillingProduct) => ({
  name: planName(product),
  price: <KeptWidth name={`price-${product.catalog_type}`}>{formatPrice(product)}</KeptWidth>,
  per: `${product.catalog_type === "team_subscription" ? "a seat " : ""}a ${product.interval}`,
  rows: productRows(product),
  extras: extras[product.catalog_type as keyof typeof extras] ?? [],
})

function usePlanInterval(off?: number) {
  const [interval, setPeriod] = useShellState<BillingInterval>("billing/billing-page.tsx:interval", "month")
  const toggle = (
    <ToggleGroup
      value={[interval]}
      onValueChange={(next) => next[0] && setPeriod(next[0] as BillingInterval)}
      variant="outline"
      spacing={0}
    >
      {Object.entries(intervals).map(([value, label]) => (
        <ToggleGroupItem key={value} value={value}>
          {value === "year" ? <YearlyLabel off={off} /> : label}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
  return [interval, toggle] as const
}

function Buy({
  workspace,
  product,
  terms,
  verb,
}: {
  workspace: Workspace
  product: BillingProduct
  terms: string | undefined
  verb: string
}) {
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
  return (
    <div className="flex flex-col gap-2">
      {checkout.isError && (
        <p className="text-destructive">
          <ErrorMessage error={checkout.error} />
        </p>
      )}
      <Button size="lg" className="w-full" disabled={!terms || checkout.isPending} onClick={() => checkout.mutate()}>
        {checkout.isPending && <CircleNotchIcon className="animate-spin" />}
        {checkout.isError && (checkout.error as ApiError).code === "provider_outcome_unknown" ? "Retry" : verb}
      </Button>
    </div>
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

/** The plan cards while the plans load: their own words, with placeholders for what the server says. */
function PlansSkeleton({ team, billing }: { team?: boolean; billing?: BillingWorkspace }) {
  const [interval, intervalToggle] = usePlanInterval()
  // The Free card says what is used of its traffic, which can take two lines.
  const used = <SentenceSkeleton>1.3 GB of 8.0 GB used</SentenceSkeleton>
  const card = (name: string, per: string, kind: keyof typeof extras, action: string) => (
    <PlanCard
      name={name}
      price={kind === "free" ? "$0" : <KeptWidth name={`price-${kind}`} className="h-6 w-10" />}
      per={per}
      rows={
        kind === "free" && billing
          ? currentPlanRows(billing)
          : planLabels.map((label, row) => ({ label, value: kind === "free" && !row ? used : planValue("w-14") }))
      }
      extras={extras[kind]}
    >
      <Button size="lg" variant={action === "Upgrade" ? "default" : "outline"} className="w-full" disabled>
        {action === "Create team" && <PlusIcon data-icon="inline-start" />}
        {action}
      </Button>
    </PlanCard>
  )
  return (
    <section className="flex flex-col gap-4">
      <SectionHeading title="Plans" action={intervalToggle} />
      <div className={cardGrid}>
        {card("Free", "forever", "free", "Current plan")}
        {!team && card("Pro", `a ${interval}`, "personal_subscription", "Upgrade")}
        {card("Teams", `a seat a ${interval}`, "team_subscription", team ? "Upgrade" : "Create team")}
      </div>
      <PurchaseTerms>Renews until you cancel.</PurchaseTerms>
    </section>
  )
}

const planValue = (width: string) => <Skeleton className={`my-[4px] ml-auto h-3 ${width}`} />
const planLimits = planLabels.slice(2)

/** The page of a workspace without a plan before billing is known: Free, and what it can buy. */
function FreeSkeleton({ team }: { team?: boolean }) {
  return (
    <div className="flex flex-col gap-10">
      <Section title="Plan">
        <Row label="Plan">{planValue("w-8")}</Row>
      </Section>
      <PlansSkeleton team={team} />
    </div>
  )
}

/**
 * The plan page before billing is known (the prerendered shell): its headings, row labels and
 * buttons as a subscribed plan shows them, with placeholders where the plan's own values go.
 */
function BillingSkeleton() {
  const button = (width: string) => <Skeleton className={`ml-auto h-8 ${width}`} />
  return (
    <div className="flex flex-col gap-10">
      <Section title="Plan" action={<Skeleton className="h-8 w-28" />}>
        {["Plan", "Renews", "Traffic included", ...planLimits].map((label) => (
          <Row key={label} label={label}>
            {planValue("w-24")}
          </Row>
        ))}
        <Row label="Billing period">{button("w-40")}</Row>
        <Row label="Cancel">{button("w-24")}</Row>
      </Section>
      <KeptPart name="team" />
      <Section title="Add bandwidth">
        <div className="flex min-h-14 items-center justify-between gap-x-6 border-b border-divider py-2 text-sm">
          <span className="flex items-center gap-2">
            <Skeleton className="size-6" />
            <Skeleton className="h-8 w-24" />
            <span className="text-muted-foreground">GB</span>
            <Skeleton className="size-6" />
          </span>
          <span className="flex items-center gap-3">
            <Skeleton className="h-3 w-8" />
            <Skeleton className="h-8 w-12" />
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
