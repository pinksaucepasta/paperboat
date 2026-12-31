import type { Metadata } from "next"
import { Suspense } from "react"
import { SetupPage } from "@/components/team/setup-page"

export const metadata: Metadata = { title: "Company setup", referrer: "no-referrer", robots: { index: false } }

/** The page behind a team's setup link: no account, no console around it. */
export default function Page() {
  return (
    <Suspense>
      <SetupPage />
    </Suspense>
  )
}
