import { Suspense } from "react"
import { ProviderReturn } from "@/components/arrivals"

export const metadata = { title: "Signing in", referrer: "no-referrer" as const }

export default function ProviderReturnPage() {
  return (
    <Suspense>
      <ProviderReturn />
    </Suspense>
  )
}
