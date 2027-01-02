import type { Metadata } from "next"
import { cookies } from "next/headers"
import Link from "next/link"
import { redirect } from "next/navigation"
import { Suspense } from "react"
import { AccountFirst } from "@/components/accounts/account-first"
import { BrandScreen, brandPrimary, brandSecondary } from "@/components/brand-screen"
import { Button } from "@/components/button"
import { isSupportReference } from "@/lib/error-reference"
import { safeReturnPath } from "@/lib/return-path"
import { controlPlaneFetch, sessionCookieNames } from "@/lib/server/control-plane"

export const metadata: Metadata = { title: "Sign-in failed" }

const refusals: Record<string, { title: string; text: string }> = {
  account_banned: {
    title: "This account can’t sign in",
    text: "This account has been disabled. If you think this is a mistake, contact support.",
  },
  ip_blocked: {
    title: "Sign-in isn’t available from this network",
    text: "Sign-in from this network was blocked. Try another network, or contact support.",
  },
}

type Search = Promise<{ reason?: string; ref?: string; return_to?: string }>

export default function SignInFailedPage({ searchParams }: { searchParams: Search }) {
  // The reason is in the address, which a static page cannot read: it streams in, and until it does nothing is said.
  return (
    <Suspense fallback={<BrandScreen>{null}</BrandScreen>}>
      <Failure searchParams={searchParams} />
    </Suspense>
  )
}

async function Failure({ searchParams }: { searchParams: Search }) {
  const { reason, ref, return_to } = await searchParams
  if (reason === "company_account_first")
    return (
      <AccountFirst open={await signedIn()} returnTo={safeReturnPath(return_to) ?? "/"}>
        {/* The hosted page allows other ways beside SAML only where the operator switched them on. */}
        <p className="text-sm text-muted-foreground">Only your company’s page opens? Contact support.</p>
      </AccountFirst>
    )
  // Someone already signed in (a stale tab, the back button) goes to the console instead.
  if (await signedIn()) redirect("/")
  const refusal = reason ? refusals[reason] : undefined
  return (
    <BrandScreen>
      <div className="flex flex-col items-center gap-3 text-center">
        <h1 className="font-heading text-[clamp(1.75rem,4vw,2.5rem)] leading-[1.1] font-semibold tracking-[-0.03em]">
          {refusal ? refusal.title : "We couldn’t sign you in"}
        </h1>
        <p className="max-w-md text-base text-white/75">
          {refusal ? refusal.text : "Nothing changed. Try again."}
          {refusal && isSupportReference(ref) && " Quote the reference below."}
        </p>
        {!refusal && (
          <div className="mt-3 flex flex-wrap justify-center gap-3">
            <Button size="lg" className={brandPrimary} render={<a href="/auth/sign-in" />} nativeButton={false}>
              Sign in
            </Button>
            <Button size="lg" className={brandSecondary} render={<Link href="/login/team" />} nativeButton={false}>
              Company sign-in
            </Button>
          </div>
        )}
        {isSupportReference(ref) && (
          <code className="rounded-md bg-white/10 px-2 py-1 text-sm text-white/85">{ref}</code>
        )}
      </div>
    </BrandScreen>
  )
}

async function signedIn() {
  const jar = await cookies()
  if (!sessionCookieNames.some((name) => jar.has(name))) return false
  const me = await controlPlaneFetch("/v1/me", { headers: { cookie: jar.toString() } }).catch(() => null)
  return me?.ok ?? false
}
