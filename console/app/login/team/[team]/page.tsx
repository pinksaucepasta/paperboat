import type { Metadata } from "next"
import { Suspense } from "react"
import { TeamSignIn } from "@/components/accounts/team-sign-in"

export const metadata: Metadata = { title: "Company sign-in", referrer: "no-referrer" }

/** A team's direct link: everybody of the team signs in at their company here. */
export default function TeamSignInPage() {
  return (
    <Suspense>
      <TeamSignIn />
    </Suspense>
  )
}
