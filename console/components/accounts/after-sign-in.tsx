"use client"

import { useState } from "react"
import { accountCall, passkeyServer, type SignInResult } from "@/lib/accounts"
import { setWorkspace } from "@/lib/workspace"
import { SecondFactorSetup } from "@/components/accounts/second-factor"
import { PasskeyOffer, passkeyOffer } from "@/components/passkey-sign-in"
import { SecondFactorForm } from "@/components/second-factor"
import { SignInCard } from "@/components/sign-in-card"

/** A full load, so the console reads the new session; someone who just joined a team lands in it. */
export function enterConsole(returnTo: string, result?: SignInResult) {
  if (result?.joined_team) setWorkspace(result.joined_team.team_id)
  window.location.assign(returnTo)
}

/** Takes a sign-in's answer: into the console, or first the step it still needs or the offer of a passkey. */
export function useSignInResult(returnTo: string) {
  const [pending, setPending] = useState<SignInResult>()
  const accept = async (result: SignInResult) =>
    result.state === "signed_in" && !(await passkeyOffer(result.passkeys))
      ? enterConsole(returnTo, result)
      : setPending(result)
  return { pending, accept }
}

/** The second factor, its set-up, the offer of a passkey, or an address still to confirm. */
export function AfterSignIn({
  result,
  accept,
  returnTo,
}: {
  result: SignInResult
  accept: (result: SignInResult) => void
  returnTo: string
}) {
  const startAgain = () => window.location.assign("/login")
  if (result.state === "second_factor")
    return (
      <SignInCard title="Second factor">
        <SecondFactorForm
          verify={(code) => accountCall<SignInResult>("POST", "second-factor/verify", { code })}
          onVerified={accept}
          startAgain={startAgain}
        />
      </SignInCard>
    )
  if (result.state === "second_factor_setup")
    return (
      <SignInCard title="Set up a second factor">
        <SecondFactorSetup onDone={() => enterConsole(returnTo, result)} startAgain={startAgain} />
      </SignInCard>
    )
  if (result.passkeys?.offer)
    return (
      <SignInCard title="Add a passkey">
        <PasskeyOffer
          options={result.passkeys.offer}
          add={passkeyServer.add}
          skip={() => accountCall("POST", "passkey-offer/answer")}
          onDone={() => enterConsole(returnTo, result)}
        />
      </SignInCard>
    )
  return (
    <SignInCard title="Check your email">
      <p className="text-sm text-muted-foreground">Open the link in it to confirm your address.</p>
    </SignInCard>
  )
}
