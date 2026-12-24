"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useEffect, useState, useSyncExternalStore } from "react"
import { accountCall, type LinkInfo, type SignInResult } from "@/lib/accounts"
import { AfterSignIn, useSignInResult } from "@/components/accounts/after-sign-in"
import { AccountCard, Failed, NewPassword, TextInput } from "@/components/accounts/parts"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"

let linkToken: string | undefined

/** The token after the link's #, which browsers send to no server; kept for this visit, past its removal from the address. */
function readToken(): string {
  if (window.location.hash.startsWith("#token="))
    linkToken = new URLSearchParams(window.location.hash.slice(1)).get("token") ?? ""
  return linkToken ?? ""
}

/** It is a secret, so it leaves the address bar and the history at once. */
function useLinkToken(): string | undefined {
  const token = useSyncExternalStore(
    () => () => {},
    readToken,
    () => undefined,
  )
  useEffect(() => {
    if (window.location.hash.startsWith("#token=")) window.history.replaceState(null, "", window.location.pathname)
  }, [token])
  return token
}

// `first_admin` and `admin` links open on the admin panel.
const headings: Record<string, { title: string; action: string }> = {
  first_admin: { title: "Create the first admin", action: "Create account" },
  reset: { title: "Choose a new password", action: "Set password" },
  invitation: { title: "You are invited", action: "Join" },
  confirm_email: { title: "Confirm your email", action: "Confirm" },
}

/** A one-time link. Opening it only reads what it is for; the button is what uses it. */
export function OneTimeLink() {
  const token = useLinkToken()
  const link = useQuery({
    queryKey: ["one-time-link", token],
    queryFn: () => accountCall<LinkInfo>("POST", "links/inspect", { token }),
    enabled: Boolean(token),
    staleTime: Infinity,
    retry: false,
  })
  const [name, setName] = useState("")
  const [password, setPassword] = useState("")
  const { pending, accept } = useSignInResult("/")
  const use = useMutation({
    mutationFn: () =>
      accountCall<SignInResult>("POST", "links/use", {
        token,
        ...(link.data?.needs_name && { name: name.trim() }),
        ...(link.data?.needs_password && { password }),
      }),
    onSuccess: accept,
  })

  if (pending) return <AfterSignIn result={pending} accept={accept} returnTo="/" />
  if (token === "" || link.isError)
    return (
      <AccountCard title="This link does not work">
        {link.error ? (
          <Failed error={link.error} />
        ) : (
          <p className="text-sm text-muted-foreground">Open it again from where you got it.</p>
        )}
        <Button size="lg" variant="outline" onClick={() => window.location.assign("/login")}>
          Go to sign-in
        </Button>
      </AccountCard>
    )
  if (!link.data)
    return (
      <AccountCard title="One-time link">
        <Skeleton className="h-7 w-full" />
        <Skeleton className="h-8 w-full" />
      </AccountCard>
    )
  const { title, action } = headings[link.data.kind] ?? { title: "One-time link", action: "Continue" }
  const { email, team_name, needs_name, needs_password } = link.data
  return (
    <AccountCard title={team_name ? `Join ${team_name}` : title}>
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          use.mutate()
        }}
      >
        {email && <p className="truncate text-sm text-muted-foreground">{email}</p>}
        {needs_name && (
          <TextInput
            label="Name"
            autoComplete="name"
            required
            maxLength={64}
            autoFocus
            value={name}
            onChange={setName}
          />
        )}
        {needs_password && <NewPassword value={password} onChange={setPassword} />}
        <Failed error={use.error} />
        <Button type="submit" size="lg" disabled={use.isPending}>
          {action}
        </Button>
      </form>
    </AccountCard>
  )
}
