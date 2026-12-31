"use client"

import { accountCall, type SignInResult } from "@/lib/accounts"
import { AfterSignIn, useSignInResult } from "@/components/accounts/after-sign-in"
import { SignInCard } from "@/components/sign-in-card"
import { OneTimeLink } from "@/components/sign-in-links"

// `first_admin` and `admin` links open on the admin panel.
const headings: Record<string, { title: string; action: string; pending: string }> = {
  first_admin: { title: "Create the first admin", action: "Create account", pending: "Creating account…" },
  reset: { title: "Choose a new password", action: "Set password", pending: "Setting password…" },
  invitation: { title: "You are invited", action: "Join", pending: "Joining…" },
  confirm_email: { title: "Confirm your email", action: "Confirm", pending: "Confirming…" },
}

export function AccountLink() {
  const { pending, accept, acceptNewPassword } = useSignInResult("/")
  if (pending) return <AfterSignIn result={pending} accept={accept} returnTo="/" />
  return (
    <OneTimeLink<SignInResult>
      Card={SignInCard}
      send={(path, body) => accountCall("POST", path, body)}
      onUsed={(result, { kind }) => (kind === "reset" ? acceptNewPassword(result) : accept(result))}
      says={({ kind, team_name }) => {
        const { title, action, pending } = headings[kind] ?? {
          title: "One-time link",
          action: "Continue",
          pending: "Continuing…",
        }
        return { title: team_name ? `Join ${team_name}` : title, action, pending }
      }}
      nameField={{ maxLength: 64, autoFocus: true }}
    />
  )
}
