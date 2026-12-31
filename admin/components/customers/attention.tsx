"use client"

import Link from "next/link"
import { useState } from "react"
import { ActionDialog } from "@/components/action-dialog"
import { TextField } from "@/components/fields"
import { NeedsAttention, type Attention } from "@/components/page"
import { ActionMenu, type DialogControl } from "@/components/row-menu"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { operatorAction, useApiQuery, useCan, useFeature, type Data, type Schemas } from "@/lib/api"
import { limitNames, paymentFailed, paymentName, stripeUrl, type Scope } from "@/lib/customers"
import { ArrowSquareOutIcon } from "@phosphor-icons/react"

type Operation = Schemas["OperatorBillingOperation"]
type Customer = {
  billing?: Schemas["OperatorBilling"]
  billing_state: string
  ban_reason?: string
  banned_at?: string
  open_abuse_reports: number
}

/** What is wrong with a customer: banned, a failed payment, used up, over a limit, reported, or a payment that waits for a decision. */
export function CustomerAttention({
  scope,
  id,
  customer: c,
  banned,
  entitlements,
  unban,
  give,
}: {
  scope: Scope
  id: string
  /** Undefined while it loads. */
  customer?: Customer
  banned: boolean
  /** Undefined while they load, null when they are not asked for or did not come. */
  entitlements?: Schemas["OperatorEntitlements"] | null
  unban: () => void
  give: () => void
}) {
  const admin = useCan("admin")
  const billing = useCan("billing")
  const operate = useCan("operate")
  const own = useFeature("own_accounts")
  const stuckRead = useApiQuery<Data<"/v1/admin/billing/workspace-operations">>(
    ["stuck-payments", scope, id],
    billing
      ? `/v1/admin/billing/workspace-operations?state=uncertain&limit=20&workspace=${encodeURIComponent(`${scope}:${id}`)}`
      : null,
    60_000,
  )
  const stuck = stuckRead.data?.items
  const stripe = stripeUrl(c?.billing?.provider_customer_id)
  const over = entitlements?.limits.filter((l) => l.limit !== null && l.used > l.limit) ?? []
  const items: (Attention | false)[] = [
    banned && {
      key: "banned",
      title: "Banned",
      detail: (
        <>
          {c?.ban_reason}
          {c?.banned_at && (
            <>
              {" "}
              (<Time iso={c.banned_at} relative />)
            </>
          )}
        </>
      ),
      action: admin && (
        <Button variant="outline" onClick={unban}>
          Lift ban
        </Button>
      ),
    },
    c !== undefined &&
      paymentFailed(c.billing_state) && {
        key: "payment",
        title: "The last payment failed",
        detail: "Stripe keeps trying and mails them.",
        action: stripe && (
          <Button
            variant="outline"
            nativeButton={false}
            render={<a href={stripe} target="_blank" rel="noopener noreferrer" />}
          >
            <ArrowSquareOutIcon data-icon="inline-start" />
            Open in Stripe
          </Button>
        ),
      },
    entitlements?.bandwidth.throttled === true && {
      key: "traffic",
      title: "Their traffic is used up, so it is slowed down",
      detail: entitlements.bandwidth.resets_at && (
        <>
          Until <Time iso={entitlements.bandwidth.resets_at} />
        </>
      ),
      action: (
        <Button variant="outline" onClick={give}>
          Give more
        </Button>
      ),
    },
    over.length > 0 && {
      key: "over",
      title: "Over a limit",
      detail: over.map((l) => `${limitNames[l.kind] ?? l.kind}: ${l.used} of ${l.limit}`).join(", "),
    },
    !own &&
      c !== undefined &&
      c.open_abuse_reports > 0 && {
        key: "abuse",
        title: c.open_abuse_reports === 1 ? "An open abuse report" : `${c.open_abuse_reports} open abuse reports`,
        action: operate && (
          <Button variant="outline" nativeButton={false} render={<Link href="/abuse" />}>
            Open reports
          </Button>
        ),
      },
    ...(stuck ?? []).map((o) => ({
      key: o.id,
      title: `${paymentName(o)} has no known result`,
      detail: (
        <>
          Started <Time iso={o.created_at} relative />. Look in Stripe what happened, then say so here.
        </>
      ),
      action: <PaymentActions operation={o} />,
    })),
  ]
  return <NeedsAttention items={items} ready={c !== undefined && entitlements !== undefined && !stuckRead.isLoading} />
}

// The server's pattern (billing/types.go): starts with a letter or digit, then letters, digits and : . _ / -, 8 to 256 long.
const evidenceOk = (v: string) => /^[A-Za-z0-9][A-Za-z0-9:._/-]{7,255}$/.test(v)

/** The three ways out of a payment whose result Stripe never told us. */
function PaymentActions({ operation: o }: { operation: Operation }) {
  const choice = (
    key: "retire" | "reconcile-checkout" | "supersede-portal",
    label: string,
    pending: string,
    description: string,
    reason: boolean,
  ) => ({
    key,
    label,
    destructive: key !== "reconcile-checkout",
    dialog: (c: DialogControl) => (
      <PaymentDialog
        {...c}
        operation={o}
        action={key}
        label={label}
        pendingLabel={pending}
        description={description}
        reason={reason}
      />
    ),
  })
  return (
    <ActionMenu
      label={`Actions for ${paymentName(o).toLowerCase()}`}
      actions={[
        ...(o.kind === "checkout"
          ? [choice("reconcile-checkout", "It was paid", "Confirming…", "They get what they bought.", false)]
          : []),
        ...(o.kind === "portal"
          ? [
              choice(
                "supersede-portal",
                "Replace the billing page",
                "Replacing…",
                "The old link stops working and they open a new one.",
                true,
              ),
            ]
          : []),
        choice(
          "retire",
          "Nothing was charged",
          "Closing…",
          "It is closed as not done. Make sure Stripe shows no charge.",
          true,
        ),
      ]}
    />
  )
}

function PaymentDialog({
  operation: o,
  action,
  label,
  pendingLabel,
  description,
  reason,
  ...control
}: {
  operation: Operation
  action: string
  label: string
  pendingLabel: string
  description: string
  reason: boolean
} & DialogControl) {
  const [evidence, setEvidence] = useState("")
  const [session, setSession] = useState("")
  const paid = action === "reconcile-checkout"
  return (
    <ActionDialog
      {...control}
      title={label}
      description={description}
      target={o.id}
      reason={reason}
      destructive={!paid}
      submitLabel={label}
      pendingLabel={pendingLabel}
      valid={evidenceOk(evidence) && (!paid || session.trim() !== "")}
      run={(h) =>
        operatorAction("POST", `/v1/admin/billing/workspace-operations/${encodeURIComponent(o.id)}/${action}`, h, {
          evidence_reference: evidence,
          ...(action === "retire" && { outcome: "not_applied" }),
          ...(paid && { provider_session_id: session.trim() }),
        })
      }
    >
      {paid && <TextField label="Checkout in Stripe" value={session} onChange={setSession} placeholder="cs_…" />}
      <TextField
        label="Where you saw it"
        value={evidence}
        onChange={setEvidence}
        maxLength={256}
        hint="The Stripe event or payment id."
      />
    </ActionDialog>
  )
}
