import type { Metadata } from "next"
import { Suspense } from "react"
import { Button } from "@/components/button"
import { CopyRow } from "@/components/copy-button"
import { SignInCard } from "@/components/sign-in-card"
import { isSupportReference } from "@/lib/error-reference"

export const metadata: Metadata = { title: "Sign-in failed" }

type Search = Promise<{ ref?: string }>

/** Where /auth/sign-in leads on a self-hosted server when it cannot start a sign-in; our own cloud has /auth/failed. */
export default function LoginFailedPage({ searchParams }: { searchParams: Search }) {
  return (
    <SignInCard title="We couldn’t sign you in">
      <p className="text-sm text-muted-foreground">Nothing changed. Try again.</p>
      <Suspense>
        <Reference searchParams={searchParams} />
      </Suspense>
      <Button size="lg" render={<a href="/auth/sign-in" />} nativeButton={false}>
        Sign in
      </Button>
    </SignInCard>
  )
}

async function Reference({ searchParams }: { searchParams: Search }) {
  const { ref } = await searchParams
  if (!isSupportReference(ref)) return null
  return <CopyRow value={ref} title={ref} className="h-9 gap-2 rounded-lg bg-muted font-mono text-xs" />
}
