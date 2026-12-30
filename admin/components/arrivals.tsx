"use client"

import { Logo } from "@/components/logo"
import { OneTimeLink, ProviderReturnCard, useProviderReturn } from "@/components/sign-in-links"
import { post, type Schemas } from "@/lib/api"
import { useParams } from "next/navigation"

// The sign-in ways of a server with its own accounts. Whatever opens the session here ends at /login, which asks for the
// second factor it still needs.

const toSignIn = () => window.location.assign("/login")
const send = <T,>(path: string, body: object) => post<T>(`/v1/auth/${path}`, body)

function Frame({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="flex w-full max-w-sm flex-col gap-4">
      <div className="flex items-center gap-3">
        <Logo className="h-[18px]" />
        <span className="font-heading text-[18px] leading-none font-semibold tracking-[-0.025em]">paperboat</span>
      </div>
      <h1 className="font-heading text-2xl font-semibold tracking-tight">{title}</h1>
      {children}
    </div>
  )
}

export function ProviderReturn() {
  const { providerId } = useParams<{ providerId: string }>()
  const { error, failed } = useProviderReturn<Schemas["SignInStep"]>(send, ({ state }) =>
    state === "tested"
      ? window.location.assign(`/settings?${new URLSearchParams({ tab: "sign-in", groups: providerId })}`)
      : toSignIn(),
  )
  return <ProviderReturnCard Card={Frame} failed={failed} failedTitle="Sign-in failed" error={error} />
}

/** The link that makes the first admin, or signs an admin back in. */
export function AdminLink() {
  return (
    <OneTimeLink
      Card={Frame}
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
