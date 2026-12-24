"use client"

import { CircleNotchIcon } from "@phosphor-icons/react"
import { useHelp } from "@/components/help-links"
import { Button } from "@/components/ui/button"

/** How long the page asks by itself before it says the payment is still unconfirmed. */
export const confirmFor = 60_000

/** Shown once the page has waited `confirmFor`: still unconfirmed, a way to look again and what to do if it stays. */
export function PaymentLate({ team, onRefresh }: { team?: string; onRefresh: () => void }) {
  const support = useHelp().find((entry) => entry.id === "support")
  return (
    <div role="status" className="flex flex-wrap items-center gap-x-4 gap-y-2 text-sm" data-payment-late>
      <p className="min-w-0 flex-1 basis-64 text-muted-foreground">
        <span className="text-foreground">Still confirming your payment{team ? ` for ${team}` : ""}.</span> If this stays
        for more than a few minutes, don’t pay again;{" "}
        {support ? (
          <a href={support.href} className="underline underline-offset-2">
            contact support
          </a>
        ) : (
          "contact support"
        )}
        .
      </p>
      <Button variant="outline" onClick={onRefresh}>
        Refresh
      </Button>
    </div>
  )
}

export function PaymentConfirming({ team }: { team?: string }) {
  return (
    <span className="flex items-center gap-1.5 text-muted-foreground">
      <CircleNotchIcon className="size-3.5 animate-spin" /> Confirming payment{team ? ` for ${team}` : ""}…
    </span>
  )
}
