import { Suspense } from "react"
import { GitHubTrip } from "@/components/settings/github-app"

export const metadata = { title: "GitHub App", referrer: "no-referrer" as const }

export default function GitHubTripPage() {
  return (
    <Suspense>
      <GitHubTrip />
    </Suspense>
  )
}
