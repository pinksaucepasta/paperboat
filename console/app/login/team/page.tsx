import type { Metadata } from "next"
import { notFound } from "next/navigation"
import { connection } from "next/server"
import { Suspense } from "react"
import { FindTeamSignIn } from "@/components/accounts/team-sign-in"
import { publicConfig } from "@/lib/runtime-config"

export const metadata: Metadata = { title: "Company sign-in", referrer: "no-referrer" }

/** For somebody who knows their work address and not their team's link. */
export default function FindTeamSignInPage() {
  return (
    <Suspense>
      <OurCloudOnly />
    </Suspense>
  )
}

/** A self-hosted server has no company sign-in per team. Its setting is read at run time, not when the page is built. */
async function OurCloudOnly() {
  await connection()
  if (publicConfig().selfHosted) notFound()
  return <FindTeamSignIn />
}
