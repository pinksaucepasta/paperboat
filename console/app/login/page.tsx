import type { Metadata } from "next"
import { cookies } from "next/headers"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import { SignIn } from "@/components/accounts/sign-in"
import { SignInCard, SignInSkeleton } from "@/components/sign-in-card"
import { safeReturnPath } from "@/lib/return-path"
import { controlPlaneFetch, sessionCookieNames } from "@/lib/server/control-plane"

export const metadata: Metadata = { title: "Sign in" }

type Search = Promise<{ return_to?: string; reauth?: string }>

/** The sign-in page of a server with its own accounts; /auth/sign-in leads here. */
export default function LoginPage({ searchParams }: { searchParams: Search }) {
  return (
    <>
      <Suspense>
        <LeaveWhenSignedIn searchParams={searchParams} />
      </Suspense>
      <Suspense
        fallback={
          <SignInCard title="Sign in">
            <SignInSkeleton />
          </SignInCard>
        }
      >
        <SignIn />
      </Suspense>
    </>
  )
}

/** Someone already signed in goes on, unless the page asked to prove it is still them (?reauth=1). */
async function LeaveWhenSignedIn({ searchParams }: { searchParams: Search }) {
  const { return_to, reauth } = await searchParams
  const jar = await cookies()
  if (reauth === "1" || !sessionCookieNames.some((name) => jar.has(name))) return null
  const me = await controlPlaneFetch("/v1/me", { headers: { cookie: jar.toString() } }).catch(() => null)
  if (me?.ok) redirect(safeReturnPath(return_to) ?? "/")
  return null
}
