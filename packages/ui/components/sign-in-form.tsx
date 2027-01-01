"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import { Button } from "@/components/button"
import { Failed } from "@/components/error-reference"
import { TextField } from "@/components/fields"
import { TextButton } from "@/components/text-button"

// The first page of a sign-in, the same in the console and the admin panel. The app says how it asks its server.

type Email = { email: string; setEmail: (email: string) => void }

/** Email and password on one page. Without `forgot` there is no way to a new password. */
export function PasswordForm<T>({
  email,
  setEmail,
  signIn,
  onSignedIn,
  forgot,
}: Email & {
  signIn: (password: string) => Promise<T>
  onSignedIn: (result: T) => void
  forgot?: () => void
}) {
  const [password, setPassword] = useState("")
  const send = useMutation({ mutationFn: () => signIn(password), onSuccess: onSignedIn })
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        send.mutate()
      }}
    >
      {/* "webauthn": the browser offers passkeys here too (passkey-sign-in.tsx). */}
      <TextField
        label="Email"
        type="email"
        autoComplete="username webauthn"
        required
        value={email}
        onChange={setEmail}
      />
      {/* The link stands beside the label but comes after the field, so Tab goes from the email to the password. */}
      <div className="relative">
        <TextField
          label="Password"
          type="password"
          autoComplete="current-password"
          required
          value={password}
          onChange={setPassword}
        />
        {forgot && (
          <TextButton
            className="absolute top-0 right-0 text-xs leading-snug text-muted-foreground hover:text-foreground hover:underline"
            onClick={forgot}
          >
            Forgot password?
          </TextButton>
        )}
      </div>
      <Failed error={send.error} />
      <Button type="submit" size="lg" disabled={send.isPending}>
        {send.isPending ? "Signing in…" : "Sign in"}
      </Button>
    </form>
  )
}

export function BackToSignIn({ onClick }: { onClick: () => void }) {
  return (
    <Button type="button" variant="outline" size="lg" onClick={onClick}>
      Back to sign-in
    </Button>
  )
}

/** Asks for the mail with the link to a new password. The link opens the console; this page keeps the way back. */
export function ForgotPassword({
  mail,
  email,
  setEmail,
  ask,
  back,
}: Email & {
  /** The server sends mail. */ mail: boolean
  ask: () => Promise<unknown>
  back: () => void
}) {
  const send = useMutation({ mutationFn: ask })
  if (!mail || send.isSuccess)
    return (
      <div className="flex flex-col gap-4">
        <p className="text-sm text-muted-foreground">
          {mail
            ? "If that address has an account, a link is on its way. It works for 20 minutes."
            : "Ask your admin for a reset link."}
        </p>
        <BackToSignIn onClick={back} />
      </div>
    )
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        send.mutate()
      }}
    >
      <TextField
        label="Email"
        type="email"
        autoComplete="username"
        required
        autoFocus
        value={email}
        onChange={setEmail}
      />
      <Failed error={send.error} />
      <Button type="submit" size="lg" disabled={send.isPending}>
        {send.isPending ? "Sending…" : "Send link"}
      </Button>
      <BackToSignIn onClick={back} />
    </form>
  )
}
