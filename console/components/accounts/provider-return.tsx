"use client"

import { useQuery } from "@tanstack/react-query"
import { useParams, useSearchParams } from "next/navigation"
import { useEffect, useState, useSyncExternalStore } from "react"
import { accountCall, afterProvider, type SignInResult } from "@/lib/accounts"
import { ApiError } from "@/lib/api"
import { AfterSignIn, enterConsole } from "@/components/accounts/after-sign-in"
import { AccountCard, Failed } from "@/components/accounts/parts"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"

/** Back from a sign-in provider: hands its answer to the server once, then goes where the sign-in was headed. */
export function ProviderReturn() {
  const { providerId } = useParams<{ providerId: string }>()
  const params = useSearchParams()
  const code = params.get("code")
  const state = params.get("state")
  const returnTo = useSyncExternalStore(
    () => () => {},
    afterProvider,
    () => "/",
  )
  const [next, setNext] = useState<SignInResult>()
  // A query, so that the code is handed over once however often this draws.
  const finish = useQuery({
    queryKey: ["provider-return", providerId, state],
    queryFn: async () => {
      const result = await accountCall<SignInResult>("POST", `providers/${encodeURIComponent(providerId)}/callback`, {
        code,
        state,
      })
      if (result.state === "signed_in") enterConsole(afterProvider(), result)
      return result
    },
    enabled: Boolean(code && state),
    staleTime: Infinity,
    gcTime: Infinity,
    retry: false,
  })
  // The address has an account: its password signs in, and the provider is connected under Account.
  const connect = finish.error instanceof ApiError && finish.error.code === "email_belongs_to_account"
  useEffect(() => {
    if (connect) window.location.replace(`/login?connect=1&return_to=${encodeURIComponent(afterProvider())}`)
  }, [connect])
  const pending = next ?? (finish.data && finish.data.state !== "signed_in" ? finish.data : undefined)
  if (pending)
    return (
      <AfterSignIn
        result={pending}
        returnTo={returnTo}
        accept={(result) => (result.state === "signed_in" ? enterConsole(returnTo, result) : setNext(result))}
      />
    )
  if (!code || !state || (finish.isError && !connect))
    return (
      <AccountCard title="We couldn’t sign you in">
        {finish.error ? (
          <Failed error={finish.error} />
        ) : (
          <p className="text-sm text-muted-foreground">The provider refused the sign-in.</p>
        )}
        <Button size="lg" onClick={() => window.location.assign("/login")}>
          Try again
        </Button>
      </AccountCard>
    )
  return (
    <AccountCard title="Signing you in">
      <Skeleton className="h-8 w-full" />
    </AccountCard>
  )
}
