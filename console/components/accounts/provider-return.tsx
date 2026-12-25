"use client"

import { useEffect, useState, useSyncExternalStore } from "react"
import { accountCall, afterProvider, type SignInResult } from "@/lib/accounts"
import { ApiError } from "@/lib/api"
import { AfterSignIn, enterConsole } from "@/components/accounts/after-sign-in"
import { AccountCard } from "@/components/accounts/parts"
import { ProviderReturnCard, useProviderReturn } from "@/components/sign-in-links"

/** Back from a sign-in provider: goes where the sign-in was headed, or to the step it still needs. */
export function ProviderReturn() {
  const returnTo = useSyncExternalStore(
    () => () => {},
    afterProvider,
    () => "/",
  )
  const [next, setNext] = useState<SignInResult>()
  const { result, error, failed } = useProviderReturn<SignInResult>(
    (path, body) => accountCall("POST", path, body),
    (result) => result.state === "signed_in" && enterConsole(afterProvider(), result),
  )
  // The address has an account: its password signs in, and the provider is connected under Account.
  const connect = error instanceof ApiError && error.code === "email_belongs_to_account"
  useEffect(() => {
    if (connect) window.location.replace(`/login?connect=1&return_to=${encodeURIComponent(afterProvider())}`)
  }, [connect])
  const pending = next ?? (result && result.state !== "signed_in" ? result : undefined)
  if (pending)
    return (
      <AfterSignIn
        result={pending}
        returnTo={returnTo}
        accept={(result) => (result.state === "signed_in" ? enterConsole(returnTo, result) : setNext(result))}
      />
    )
  return (
    <ProviderReturnCard
      Card={AccountCard}
      failed={failed && !connect}
      failedTitle="We couldn’t sign you in"
      error={error}
    />
  )
}
