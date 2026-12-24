import { Suspense } from "react"
import { ProviderReturn } from "@/components/sign-in-links"

export const metadata = { title: "Signing in", referrer: "no-referrer" as const }

export default function ProviderReturnPage() {
  return (
    <div className="flex min-h-svh items-center justify-center p-6">
      <Suspense>
        <ProviderReturn />
      </Suspense>
    </div>
  )
}
