"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { AuthenticatorCode } from "@/components/authenticator-code"
import { Button } from "@/components/button"
import { CodeField } from "@/components/code-field"
import { errorToast, Failed } from "@/components/error-reference"
import { LoadError } from "@/components/load-error"
import { needsSignIn } from "@/lib/api-error"
import { RecoveryCodes } from "@/components/recovery-codes"

// The authenticator's part of a sign-in, the same in the console and the admin panel. The app says how it asks its server.

/** Leaves the half-done sign-in; rejects when that failed, and the person stays where they are. */
type StartAgain = () => unknown

function StartAgainButton({ startAgain }: { startAgain: StartAgain }) {
  const leave = useMutation({
    mutationFn: async () => startAgain(),
    onError: (error) => errorToast("Couldn’t start again", error),
  })
  return (
    <Button type="button" variant="outline" size="lg" disabled={leave.isPending} onClick={() => leave.mutate()}>
      Start again
    </Button>
  )
}

/** The code of the authenticator, or a recovery code. */
export function SecondFactorForm<T>({
  verify,
  onVerified,
  startAgain,
}: {
  verify: (code: string) => Promise<T>
  onVerified: (result: T) => void
  startAgain: StartAgain
}) {
  const [code, setCode] = useState("")
  const send = useMutation({ mutationFn: () => verify(code), onSuccess: onVerified })
  return (
    <form
      className="flex flex-col gap-4"
      onSubmit={(event) => {
        event.preventDefault()
        send.mutate()
      }}
    >
      <CodeField recovery autoFocus value={code} onChange={setCode} error={send.error} />
      <Failed error={send.error} />
      <Button type="submit" size="lg" disabled={send.isPending}>
        {send.isPending ? "Signing in…" : "Sign in"}
      </Button>
      <StartAgainButton startAgain={startAgain} />
    </form>
  )
}

/** Scan, enter a code to confirm, then keep the recovery codes. */
export function SecondFactorSetup<T extends { recovery_codes: string[] }>({
  start,
  confirm,
  onDone,
  startAgain,
}: {
  start: () => Promise<{ secret: string; uri: string }>
  confirm: (code: string) => Promise<T>
  onDone: (confirmed: T) => void
  /** Missing where it is set up outside a sign-in. */
  startAgain?: StartAgain
}) {
  // Asked once per opening: a second request would replace the key on screen.
  const setup = useQuery({
    queryKey: ["second-factor-setup"],
    queryFn: start,
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })
  const [code, setCode] = useState("")
  const send = useMutation({ mutationFn: () => confirm(code) })

  const confirmed = send.data
  if (confirmed)
    return (
      <div className="flex flex-col gap-4">
        <p className="text-sm text-muted-foreground">Save these recovery codes. They are not shown again.</p>
        <RecoveryCodes codes={confirmed.recovery_codes} />
        <Button size="lg" onClick={() => onDone(confirmed)}>
          I saved them
        </Button>
      </div>
    )
  if (setup.isError)
    return (
      <div role="alert" className="flex flex-col gap-4">
        {needsSignIn(setup.error) ? (
          <Failed error={setup.error} />
        ) : (
          <LoadError what="the key" error={setup.error} retry={() => setup.refetch()} className="py-0" />
        )}
        {startAgain && <StartAgainButton startAgain={startAgain} />}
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
      <p className="text-sm text-balance text-muted-foreground">Scan with an authenticator app, or type the key.</p>
      <AuthenticatorCode {...setup.data} />
      <CodeField value={code} onChange={setCode} error={send.error} />
      <Failed error={send.error} />
      <Button type="submit" size="lg" disabled={!setup.data || send.isPending}>
        {send.isPending ? "Confirming…" : "Confirm"}
      </Button>
    </form>
  )
}
