"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { useApiQuery, type Workspace } from "@/lib/api"
import {
  billingProductsQuery,
  billingQuery,
  formatPrice,
  samlProduct,
  setSaml,
  type BillingWorkspace,
} from "@/lib/billing"
import { Button } from "@/components/button"
import { ConfirmAction } from "@/components/list-toolbar"
import { Section, SettingRow } from "@/components/section"
import { useTimeFormat } from "@/lib/use-time-format"

/** Why the add-on cannot be changed right now, when it cannot. */
function blocked(billing: BillingWorkspace, date: (iso: string) => string): string | undefined {
  if (billing.granted) return "Subscribe to add SAML."
  if (billing.state !== "active" && billing.state !== "trialing")
    return "The add-on can be changed while the plan is active."
  if (billing.cancel_at_period_end) return "The plan ends at the end of this period, so the add-on can’t be changed."
  if (billing.scheduled_seats != null && billing.scheduled_seats_at)
    return `A seat reduction takes effect on ${date(billing.scheduled_seats_at)}. Change the add-on after that.`
}

/**
 * Company sign-in with OpenID Connect is part of the Team plan; SAML is its one paid add-on: a second item on the team's
 * subscription, charged now, prorated to the billing date. Removing keeps it to the end of the paid period.
 */
export function Addons({ workspace, billing }: { workspace: Workspace; billing: BillingWorkspace }) {
  const time = useTimeFormat()
  const queryClient = useQueryClient()
  const products = useApiQuery(billingProductsQuery(workspace))
  const [asking, setAsking] = useState(false)
  const date = (iso: string) => time.date(iso, "date")
  const interval = billing.product?.interval ?? "month"
  const running = Boolean(billing.addon) && !billing.addon_until
  const product = samlProduct(products.data, interval)
  const price = product && `${formatPrice(product)} each ${interval}`
  const reason = billing.can_manage ? blocked(billing, date) : undefined
  const state = billing.addon_until
    ? `Ends ${date(billing.addon_until)}`
    : billing.saml_addon
      ? "On"
      : price
        ? `${price}. Okta, Microsoft and Google with OpenID Connect need no add-on.`
        : "Off"
  return (
    <Section title="Add-ons">
      <SettingRow label="SAML company sign-in" description={reason ?? state}>
        {billing.can_manage && (
          <Button
            variant="outline"
            disabled={Boolean(reason) || (!running && !product)}
            onClick={() => setAsking(true)}
          >
            {running ? "Remove" : "Add SAML"}
          </Button>
        )}
      </SettingRow>
      <ConfirmAction
        open={asking}
        onOpenChange={setAsking}
        title={running ? "Remove SAML?" : "Add SAML?"}
        description={
          running
            ? "It keeps working until the end of the paid period. No credit is given."
            : `Charged now, prorated to the billing date${price ? `, then ${price}` : ""}. The plan’s terms and refund policy apply.`
        }
        destructive={running}
        action={running ? "Remove SAML" : "Add SAML"}
        pending={running ? "Removing…" : "Adding…"}
        mutation={{
          mutationFn: () => setSaml(workspace, !running),
          onSuccess: () => queryClient.invalidateQueries({ queryKey: billingQuery(workspace).queryKey }),
        }}
      />
    </Section>
  )
}
