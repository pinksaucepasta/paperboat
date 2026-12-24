"use client"

import type { ReactNode } from "react"
import { clientConfigQuery, useApiQuery } from "@/lib/api"

/** The version of the purchase terms the server sells under, sent with every purchase; undefined until it is known. */
export const usePurchaseTerms = () => useApiQuery(clientConfigQuery).data?.purchase_consent?.version

/**
 * One line beside a buy button. The buyer agrees to the full wording on Stripe's payment page, which refuses to
 * pay without its tick (server billing/stripe_tax.go), so the console does not ask a second time.
 */
export function PurchaseTerms({ children }: { children?: ReactNode }) {
  const config = useApiQuery(clientConfigQuery)
  return (
    <p className="py-2 text-xs text-muted-foreground">
      {config.isError ? (
        <span role="alert">The terms could not be loaded. Reload the page to buy.</span>
      ) : (
        <>{children} You accept the terms and refund policy on the payment page.</>
      )}
    </p>
  )
}
