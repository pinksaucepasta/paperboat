"use client"

import { useQuery } from "@tanstack/react-query"
import { useRef, useState } from "react"
import { accountCall, passkeyServer, signInOptionsQuery, type SignInResult } from "@/lib/accounts"
import { setWorkspace } from "@/lib/workspace"
import { SecondFactorSetup } from "@/components/accounts/second-factor"
import { PasskeyOffer, passkeyOffer } from "@/components/passkey-sign-in"
import { SecondFactorForm } from "@/components/second-factor"
import { Button } from "@/components/button"
import { SignInCard } from "@/components/sign-in-card"
import { BackToSignIn } from "@/components/sign-in-form"

/** A full load, so the console reads the new session; someone who just joined a team lands in it. */
export function enterConsole(returnTo: string, result?: SignInResult) {
  if (result?.joined_team) setWorkspace(result.joined_team.team_id)
  window.location.assign(returnTo)
}

/** Takes a sign-in's answer: into the console, or first the step it still needs or the offer of a passkey. */
export function useSignInResult(returnTo: string) {
  const [pending, setPending] = useState<SignInResult>()
  // Also when a second factor comes between the new password and the console.
  const newPassword = useRef(false)
  const accept = async (result: SignInResult) => {
    const offered = result.state === "signed_in" && (await passkeyOffer(result.passkeys))
    const kept = newPassword.current && Boolean(result.passkeys?.accepted.length)
    if (result.state === "signed_in" && !offered && !kept) enterConsole(returnTo, result)
    else setPending(result)
  }
  const acceptNewPassword = (result: SignInResult) => {
    newPassword.current = true
    return accept(result)
  }
  return { pending, accept, acceptNewPassword }
}

/** The account is made, and an admin has to approve it. */
function WaitingForApproval({ back }: { back: () => void }) {
  const mail = useQuery(signInOptionsQuery).data?.mail
  return (
    <SignInCard title="Waiting for approval">
      <p className="text-sm text-muted-foreground">
        An admin of this server has to let you in.{mail ? " You get an email then." : " Try to sign in again later."}
      </p>
      <BackToSignIn onClick={back} />
    </SignInCard>
  )
}

/** Waiting for an admin, the second factor, its set-up, the offer of a passkey, the passkeys that a new password kept, or an address still to confirm. */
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
  if (result.state === "waiting") return <WaitingForApproval back={startAgain} />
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
        <SecondFactorSetup
          onDone={({ passkeys }) => accept({ ...result, state: "signed_in", passkeys })}
          startAgain={startAgain}
        />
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
  if (result.state === "signed_in")
    return (
      <SignInCard title="Password changed">
        <p className="text-sm text-balance text-muted-foreground">
          Your passkeys still sign you in. Remove any that is not yours under Account.
        </p>
        <Button size="lg" onClick={() => enterConsole(returnTo, result)}>
          Continue
        </Button>
      </SignInCard>
    )
  return (
    <SignInCard title="Check your email">
      <p className="text-sm text-muted-foreground">Open the link in it to confirm your address.</p>
    </SignInCard>
  )
}
