"use client"

import { MinusIcon, PlusIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ApiError, idempotencyKey, useApiQuery, type Workspace } from "@/lib/api"
import {
  allowanceWindow,
  billingLive,
  billingProductsQuery,
  billingQuery,
  buyTopup,
  topupDefaults,
  formatMoney,
  formatPrice,
  notLiveTitle,
  openPortal,
  planEnded,
  seatPreviewKey,
  seatPreviewQuery,
  setSeats,
  type BillingWorkspace,
  type ChangePreview,
} from "@/lib/billing"
import { formatBytes } from "@/lib/format"
import { useCount } from "@/lib/last-count"
import { Skeleton } from "@/components/ui/skeleton"
import { Row, Section } from "@/components/section"
import { Button } from "@/components/button"
import { TextButton } from "@/components/text-button"
import { Input } from "@/components/input"
import { PurchaseTerms, usePurchaseTerms } from "@/components/billing/purchase-terms"
import { useTimeFormat } from "@/lib/use-time-format"
import { ErrorMessage } from "@/components/error-reference"
import { Label } from "@/components/label"
import { useShellState } from "@/lib/use-shell-state"

const gigabyte = 1e9

/** Refetches the plan after any change so every row shows the server's state. */
function useRefreshBilling(workspace: Workspace) {
  const queryClient = useQueryClient()
  return () => queryClient.invalidateQueries({ queryKey: billingQuery(workspace).queryKey })
}

/** "Charged now $X · then $Y on Nov 18": the line every paid change shows before it is confirmed. */
export function PreviewLine({ preview, pending }: { preview?: ChangePreview; pending: boolean }) {
  const time = useTimeFormat()
  if (!billingLive.seats) return null
  if (pending || !preview) return <span className="text-muted-foreground">Calculating…</span>
  return (
    <span className="text-muted-foreground">
      {formatMoney(preview.amount_due_now, preview.currency)} now · then{" "}
      {formatMoney(preview.next_invoice_amount, preview.currency)} on {time.date(preview.next_invoice_at, "date")}
    </span>
  )
}

/**
 * Seats are bought, members and pending invitations use them. Adding seats is
 * charged now, prorated to the billing date; removing them lowers the next invoice only.
 */
export function Seats({ workspace, billing }: { workspace: Workspace; billing: BillingWorkspace }) {
  const bought = billing.seats_bought
  const time = useTimeFormat()
  const used = billing.seats_used ?? billing.members
  const [quantity, setQuantity] = useShellState("billing/billing-sections.tsx:quantity", bought)
  const refresh = useRefreshBilling(workspace)
  const queryClient = useQueryClient()
  const changed = quantity !== bought
  const preview = useApiQuery({ ...seatPreviewQuery(workspace, quantity), enabled: billingLive.seats && changed })
  const save = useMutation({
    mutationFn: () => setSeats(workspace, quantity, preview.data!),
    // A removal takes effect at renewal, so the bought count stays: show it, with the scheduled count below.
    onSuccess: () => {
      if (quantity < bought) setQuantity(bought)
      return refresh()
    },
    // A price that changed meanwhile is read again, so the next click is about the new one.
    onError: () => Promise.all([refresh(), queryClient.invalidateQueries({ queryKey: seatPreviewKey(workspace) })]),
  })
  const live = billingLive.seats
  if (!billing.can_manage)
    return (
      <Section title="Seats">
        <Row label="Seats">{`${bought} · ${used} used`}</Row>
      </Section>
    )
  // Granted seats are fixed by the grant; changing them needs a subscription.
  if (billing.granted)
    return (
      <Section title="Seats">
        <Row label="Seats">{`${billing.seats_granted ?? bought} granted · ${used} used`}</Row>
        <p className="py-2 text-sm text-muted-foreground">Subscribe to change seats.</p>
      </Section>
    )
  return (
    <Section title="Seats">
      {billing.seats_granted != null && <Row label="Seats granted">{`${billing.seats_granted} · ${used} used`}</Row>}
      <div className="flex min-h-12 flex-wrap items-center justify-between gap-x-6 gap-y-2 border-b border-divider py-2 text-sm">
        <span className="flex items-center gap-2">
          <Button
            variant="outline"
            size="icon-lg"
            aria-label="Remove a seat"
            disabled={!live || quantity <= Math.max(1, used)}
            title={live ? undefined : notLiveTitle}
            onClick={() => setQuantity(quantity - 1)}
          >
            <MinusIcon />
          </Button>
          <span className="min-w-16 text-center tabular-nums">
            {quantity} {quantity === 1 ? "seat" : "seats"}
          </span>
          <Button
            variant="outline"
            size="icon-lg"
            aria-label="Add a seat"
            disabled={!live}
            title={live ? undefined : notLiveTitle}
            onClick={() => setQuantity(quantity + 1)}
          >
            <PlusIcon />
          </Button>
        </span>
        {changed ? (
          <span className="flex items-center gap-3">
            <PreviewLine preview={preview.data} pending={preview.isPending} />
            <TextButton onClick={() => setQuantity(bought)}>Reset</TextButton>
            <Button disabled={save.isPending || !preview.data || preview.isFetching} onClick={() => save.mutate()}>
              {quantity > bought ? "Buy seats" : "Remove seats"}
            </Button>
          </span>
        ) : (
          <span className="text-muted-foreground">
            {used} used · {Math.max(0, bought - used)} free
          </span>
        )}
      </div>
      {!changed && billing.scheduled_seats != null && billing.scheduled_seats_at && (
        <p className="py-2 text-sm text-muted-foreground">
          {`${bought} ${bought === 1 ? "seat" : "seats"} until ${time.date(billing.scheduled_seats_at, "date")}, then ${billing.scheduled_seats}${billing.cancel_at_period_end ? " if you keep the plan" : ""}.`}
        </p>
      )}
      {quantity < bought && changed && (
        <p className="py-2 text-sm text-muted-foreground">Removed seats stay paid until the billing date.</p>
      )}
      {save.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={save.error} />
        </p>
      )}
    </Section>
  )
}

/**
 * Monthly ↔ yearly and cancelling happen in Stripe's portal, which shows the prorated charge and
 * confirms the change; the webhook updates the plan here when the user returns.
 */
export function PlanActions({ workspace, billing }: { workspace: Workspace; billing: BillingWorkspace }) {
  const time = useTimeFormat()
  const products = useApiQuery(billingProductsQuery(workspace))
  const portal = useMutation({
    mutationFn: () => openPortal(workspace, idempotencyKey()),
    onSuccess: (url) => window.location.assign(url),
  })
  const current = billing.product
  const other =
    current &&
    products.data?.find(
      (p) => p.catalog_type === current.catalog_type && p.interval !== current.interval && p.price_verified,
    )
  const switches = useCount("switches", products.isPending ? undefined : Number(Boolean(other)), 1) === 1
  if (!current || !billing.can_manage || billing.granted || planEnded(billing, time.now)) return null
  return (
    <>
      {switches && !other && (
        <Row label="Billing period">
          <Skeleton className="h-8 w-40" />
        </Row>
      )}
      {other && (
        <Row label="Billing period">
          <Button variant="outline" disabled={portal.isPending} onClick={() => portal.mutate()}>
            {other.interval === "year" ? "Switch to yearly" : "Switch to monthly"} · {formatPrice(other)}/
            {other.interval}
          </Button>
        </Row>
      )}
      <Row label={billing.cancel_at_period_end ? "Canceled" : "Cancel"}>
        <Button variant="outline" disabled={portal.isPending} onClick={() => portal.mutate()}>
          {billing.cancel_at_period_end ? "Keep plan" : "Cancel plan"}
        </Button>
      </Row>
      {portal.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={portal.error} />
        </p>
      )}
    </>
  )
}

/**
 * Buy more hosted bandwidth on top of the plan: any multiple of 100 GB up to 10,000 GB at a time,
 * priced per 100 GB by the server's top-up product. It lasts until used.
 */
export function TopUps({ workspace, billing }: { workspace: Workspace; billing: BillingWorkspace }) {
  const products = useApiQuery({ ...billingProductsQuery(workspace), enabled: billingLive.topups })
  const product = products.data?.find((p) => p.catalog_type === "top_up" && p.price_verified)
  const step = product?.unit_bytes ?? topupDefaults.unitBytes
  const max = product?.max_quantity ?? topupDefaults.maxQuantity
  const time = useTimeFormat()
  const [units, setUnits] = useShellState("billing/billing-sections.tsx:units", 1)
  const terms = usePurchaseTerms()
  // Same rule as plan Checkout: an unknown provider outcome keeps the key so a retry can't buy twice.
  const [key, setKey] = useState(idempotencyKey)
  const buy = useMutation({
    mutationFn: () => buyTopup(workspace, product!, units, key, terms!),
    onSuccess: (url) => window.location.assign(url),
    onError: (error) => {
      if (!(error instanceof ApiError && error.code === "provider_outcome_unknown")) setKey(idempotencyKey())
    },
  })
  // Top-ups extend a paid plan's allowance; Free upgrades first (server: 409 paid_plan_required).
  if (!billing.can_manage || !billing.product_code || billing.granted || planEnded(billing, time.now)) return null
  const live = billingLive.topups && Boolean(product)
  // The server gives each top-up its own expiry; before the first one, the month's end.
  const expiry = billing.topups?.at(-1)?.expires_at ?? allowanceWindow(billing).end
  const expires = expiry && time.date(expiry, "date")
  const total = product?.unit_amount != null ? formatMoney(product.unit_amount * units, product.currency) : null
  return (
    <Section
      title="Add bandwidth"
      action={
        billing.topup_bytes_remaining ? (
          <span className="text-xs text-muted-foreground">{formatBytes(billing.topup_bytes_remaining)} extra left</span>
        ) : undefined
      }
    >
      <div className="flex min-h-14 flex-wrap items-center justify-between gap-x-6 gap-y-2 border-b border-divider py-2 text-sm">
        <span className="flex items-center gap-2">
          <Button
            variant="outline"
            size="icon-lg"
            aria-label="100 GB less"
            disabled={units <= 1}
            onClick={() => setUnits(units - 1)}
          >
            <MinusIcon />
          </Button>
          <Label className="flex items-center gap-1.5">
            <Input
              type="number"
              aria-label="Gigabytes"
              className="w-24 text-right tabular-nums"
              min={step / gigabyte}
              max={(step * max) / gigabyte}
              step={step / gigabyte}
              value={(units * step) / gigabyte}
              onChange={(event) => {
                const gb = Number(event.target.value)
                if (Number.isFinite(gb)) setUnits(Math.min(max, Math.max(1, Math.round((gb * gigabyte) / step))))
              }}
            />
            <span className="text-muted-foreground">GB</span>
          </Label>
          <Button
            variant="outline"
            size="icon-lg"
            aria-label="100 GB more"
            disabled={units >= max}
            onClick={() => setUnits(units + 1)}
          >
            <PlusIcon />
          </Button>
        </span>
        <span className="flex items-center gap-3">
          {total && <span className="tabular-nums">{total}</span>}
          <Button
            disabled={!live || !terms || buy.isPending}
            title={live ? undefined : notLiveTitle}
            onClick={() => buy.mutate()}
          >
            Buy
          </Button>
        </span>
      </div>
      <PurchaseTerms>
        Adds to this billing period.
        {expires && ` Unused bandwidth ends when your plan renews on ${expires}.`}
      </PurchaseTerms>
      {buy.isError && (
        <p className="py-2 text-sm text-destructive">
          <ErrorMessage error={buy.error} />
        </p>
      )}
    </Section>
  )
}
