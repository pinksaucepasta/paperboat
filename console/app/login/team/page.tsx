import type { Metadata } from "next"
import { Suspense } from "react"
import { FindTeamSignIn } from "@/components/accounts/team-sign-in"

export const metadata: Metadata = { title: "Company sign-in", referrer: "no-referrer" }

/** For somebody who knows their work address and not their team's link. */
export default function FindTeamSignInPage() {
  return (
    <Suspense>
      <FindTeamSignIn />
    </Suspense>
  )
}
