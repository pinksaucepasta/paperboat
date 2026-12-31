import type { Metadata } from "next"
import Link from "next/link"
import { Button } from "@/components/button"
import { SignInCard } from "@/components/sign-in-card"

export const metadata: Metadata = { title: "Sign-out failed" }

/** Where /auth/sign-out leads when it could not end the session. */
export default function SignOutFailedPage() {
  return (
    <SignInCard title="We couldn’t sign you out">
      <p className="text-sm text-muted-foreground">You may still be signed in. Try again.</p>
      <form action="/auth/sign-out" method="post" className="grid">
        <Button size="lg" type="submit">
          Sign out
        </Button>
      </form>
      <Button size="lg" variant="outline" render={<Link href="/" />} nativeButton={false}>
        Back to the console
      </Button>
    </SignInCard>
  )
}
