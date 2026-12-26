"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { accountCall, type SignInResult } from "@/lib/accounts"
import { setWorkspace } from "@/lib/workspace"
import { AccountCard } from "@/components/accounts/parts"
import { Failed } from "@/components/error-reference"
import { SecondFactorSetup } from "@/components/accounts/second-factor"
import { Button } from "@/components/button"
import { CodeField } from "@/components/code-field"

/** A full load, so the console reads the new session; someone who just joined a team lands in it. */
export function enterConsole(returnTo: string, result?: SignInResult) {
  if (result?.joined_team) setWorkspace(result.joined_team.team_id)
  window.location.assign(returnTo)
}

/** Takes a sign-in's answer: straight into the console, or the step it still needs. */
export function useSignInResult(returnTo: string) {
  const [pending, setPending] = useState<SignInResult>()
  const accept = (result: SignInResult) =>
    result.state === "signed_in" ? enterConsole(returnTo, result) : setPending(result)
  return { pending, accept }
}

/** The second factor, its set-up, or an address still to confirm. */
export function AfterSignIn({
  result,
  accept,
  returnTo,
}: {
  result: SignInResult
  accept: (result: SignInResult) => void
  returnTo: string
}) {
  if (result.state === "second_factor") return <SecondFactor accept={accept} />
  if (result.state === "second_factor_setup")
    return (
      <AccountCard title="Set up a second factor">
        <SecondFactorSetup onDone={() => enterConsole(returnTo, result)} />
      </AccountCard>
    )
  return (
    <AccountCard title="Check your email">
      <p className="text-sm text-muted-foreground">Open the link in it to confirm your address.</p>
    </AccountCard>
  )
}

function SecondFactor({ accept }: { accept: (result: SignInResult) => void }) {
  const [code, setCode] = useState("")
  const verify = useMutation({
    mutationFn: () => accountCall<SignInResult>("POST", "second-factor/verify", { code }),
    onSuccess: accept,
  })
  return (
    <AccountCard title="Second factor">
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          verify.mutate()
        }}
      >
        <CodeField recovery autoFocus value={code} onChange={setCode} error={verify.error} />
        <Failed error={verify.error} />
        <Button type="submit" size="lg" disabled={verify.isPending}>
          {verify.isPending ? "Signing in…" : "Sign in"}
        </Button>
        <Button type="button" variant="outline" size="lg" onClick={() => window.location.assign("/login")}>
          Start again
        </Button>
      </form>
    </AccountCard>
  )
}
