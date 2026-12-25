"use client"

import { accountCall, type SignInResult } from "@/lib/accounts"
import { AfterSignIn, useSignInResult } from "@/components/accounts/after-sign-in"
import { AccountCard } from "@/components/accounts/parts"
import { OneTimeLink } from "@/components/sign-in-links"

// `first_admin` and `admin` links open on the admin panel.
const headings: Record<string, { title: string; action: string }> = {
  first_admin: { title: "Create the first admin", action: "Create account" },
  reset: { title: "Choose a new password", action: "Set password" },
  invitation: { title: "You are invited", action: "Join" },
  confirm_email: { title: "Confirm your email", action: "Confirm" },
}

export function AccountLink() {
  const { pending, accept } = useSignInResult("/")
  if (pending) return <AfterSignIn result={pending} accept={accept} returnTo="/" />
  return (
    <OneTimeLink<SignInResult>
      Card={AccountCard}
      send={(path, body) => accountCall("POST", path, body)}
      onUsed={accept}
      says={({ kind, team_name }) => {
        const { title, action } = headings[kind] ?? { title: "One-time link", action: "Continue" }
        return { title: team_name ? `Join ${team_name}` : title, action }
      }}
      nameField={{ maxLength: 64, autoFocus: true }}
    />
  )
}
