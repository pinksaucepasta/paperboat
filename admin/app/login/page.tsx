import { Suspense } from "react"
import { LoginForm } from "@/components/login-form"
import { SignInCard, SignInSkeleton } from "@/components/sign-in-card"

export const metadata = { title: "Sign in" }

export default function LoginPage() {
  return (
    <Suspense
      fallback={
        <SignInCard admin title="Sign in">
          <SignInSkeleton />
        </SignInCard>
      }
    >
      <LoginForm />
    </Suspense>
  )
}
