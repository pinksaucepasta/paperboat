"use client"

import { useEffect } from "react"
import { Checkbox } from "@/components/ui/checkbox"
import { clientConfigQuery, useApiQuery } from "@/lib/api"

/**
 * The consent every purchase needs before it reaches Stripe (marketing /legal/refunds): the plan renews until
 * cancelled, payments are not refunded except where the law requires it, and the service starts at once (an
 * EU/UK consumer who withdraws within 14 days pays for the service up to then).
 * The server owns the wording and its version (client configuration `purchase_consent`); `terms` is the version
 * the buyer ticked, sent with the purchase, or null while unticked.
 */
export function CheckoutConsent({
  terms,
  onChange,
  asked = false,
}: {
  terms: string | null
  onChange: (terms: string | null) => void
  /** Buy was pressed without the tick: point at it. */
  asked?: boolean
}) {
  const config = useApiQuery(clientConfigQuery)
  const consent = config.data?.purchase_consent
  // A version ticked before the wording changed is no longer what the buyer read.
  useEffect(() => {
    if (terms !== null && consent && terms !== consent.version) onChange(null)
  }, [terms, consent, onChange])
  return (
    <label className="flex items-start gap-2 py-2 text-xs text-muted-foreground">
      <Checkbox
        className="mt-0.5"
        disabled={!consent}
        checked={terms !== null}
        aria-invalid={asked && terms === null}
        onCheckedChange={(on) => onChange(on && consent ? consent.version : null)}
      />
      <span>
        {asked && terms === null && consent && (
          <span role="alert" className="block text-destructive">
            Tick this to continue.
          </span>
        )}
        {consent?.text ?? (config.isError ? "The terms could not be loaded. Reload the page to buy." : "Loading the terms…")}
      </span>
    </label>
  )
}
