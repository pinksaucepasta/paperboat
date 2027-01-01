import type { Metadata } from "next"
import { Suspense } from "react"
import { TeamSignInReturn } from "@/components/accounts/team-sign-in"

export const metadata: Metadata = { title: "Signing in", referrer: "no-referrer" }

export default function TeamSignInReturnPage() {
  return (
    <Suspense>
      <TeamSignInReturn />
    </Suspense>
  )
}
