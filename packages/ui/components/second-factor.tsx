"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { AuthenticatorCode } from "@/components/authenticator-code"
import { Button } from "@/components/button"
import { CodeField } from "@/components/code-field"
import { Failed } from "@/components/error-reference"
import { RecoveryCodes } from "@/components/recovery-codes"
import { Skeleton } from "@/components/ui/skeleton"

// The authenticator's part of a sign-in, the same in the console and the admin panel. The app says how it asks its server.

/** The code of the authenticator, or a recovery code. */
export function SecondFactorForm<T>({
  verify,
  onVerified,
  startAgain,
}: {
  verify: (code: string) => Promise<T>
  onVerified: (result: T) => void
  startAgain: () => void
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
      <Button type="button" variant="outline" size="lg" onClick={startAgain}>
        Start again
      </Button>
    </form>
  )
}

/** Scan, enter a code to confirm, then keep the recovery codes. */
export function SecondFactorSetup({
  start,
  confirm,
  onDone,
}: {
  start: () => Promise<{ secret: string; uri: string }>
  confirm: (code: string) => Promise<{ recovery_codes: string[] }>
  onDone: () => void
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

  if (send.data)
    return (
      <div className="flex flex-col gap-4">
        <p className="text-sm text-muted-foreground">Save these recovery codes. They are not shown again.</p>
        <RecoveryCodes codes={send.data.recovery_codes} />
        <Button size="lg" onClick={onDone}>
          I saved them
        </Button>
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
      {setup.data ? (
        <AuthenticatorCode {...setup.data} />
      ) : setup.isError ? (
        <Failed error={setup.error} />
      ) : (
        <Skeleton className="size-48 self-center" />
      )}
      <CodeField value={code} onChange={setCode} error={send.error} />
      <Failed error={send.error} />
      <Button type="submit" size="lg" disabled={!setup.data || send.isPending}>
        {send.isPending ? "Confirming…" : "Confirm"}
      </Button>
    </form>
  )
}
