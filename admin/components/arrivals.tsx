"use client"

import { AccountCard } from "@/components/accounts/parts"
import { OneTimeLink, ProviderReturnCard, useProviderReturn } from "@/components/sign-in-links"
import { post } from "@/lib/api"

// The sign-in ways of a server with its own accounts. Whatever opens the session here ends at /login, which asks for the
// second factor it still needs.

const toSignIn = () => window.location.assign("/login")
const send = <T,>(path: string, body: object) => post<T>(`/v1/auth/${path}`, body)

export function ProviderReturn() {
  const { error, failed } = useProviderReturn(send, toSignIn)
  return <ProviderReturnCard Card={AccountCard} failed={failed} failedTitle="Sign-in failed" error={error} />
}

/** The link that makes the first admin, or signs an admin back in. */
export function AdminLink() {
  return (
    <OneTimeLink
      Card={AccountCard}
      send={send}
      onUsed={toSignIn}
      says={({ kind }) => ({
        title: kind === "first_admin" ? "Create the first admin" : "Admin sign-in",
        action: "Continue",
        pending: "Continuing…",
      })}
      nameField={{ maxLength: 80 }}
    />
  )
}
