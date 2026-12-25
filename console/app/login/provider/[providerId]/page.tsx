import type { Metadata } from "next"
import { Suspense } from "react"
import { ProviderReturn } from "@/components/accounts/provider-return"

export const metadata: Metadata = { title: "Signing in", referrer: "no-referrer" }

export default function ProviderReturnPage() {
  return (
    <Suspense>
      <ProviderReturn />
    </Suspense>
  )
}
