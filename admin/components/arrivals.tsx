"use client"

import { SignInCard } from "@/components/sign-in-card"
import { OneTimeLink, ProviderReturnCard, useProviderReturn } from "@/components/sign-in-links"
import { post } from "@/lib/api"

// The sign-in ways of a server with its own accounts. Whatever opens the session here ends at /login, which asks for the
// second factor it still needs.

const toSignIn = () => window.location.assign("/login")
const send = <T,>(path: string, body: object) => post<T>(`/v1/auth/${path}`, body)

const Card = (props: { title: string; children: React.ReactNode }) => <SignInCard admin {...props} />

export function ProviderReturn() {
  const { error, failed } = useProviderReturn(send, toSignIn)
  return <ProviderReturnCard Card={Card} failed={failed} failedTitle="We couldn’t sign you in" error={error} />
}

/** The link that makes the first admin, or signs an admin back in. */
export function AdminLink() {
  return (
    <OneTimeLink
      Card={Card}
      send={send}
      onUsed={toSignIn}
      says={({ kind }) => ({
        title: kind === "first_admin" ? "Create the first admin" : "Sign in",
        action: "Continue",
        pending: "Continuing…",
      })}
      nameField={{ maxLength: 80 }}
    />
  )
}
