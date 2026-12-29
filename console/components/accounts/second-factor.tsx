"use client"

import { useMutation, useQuery } from "@tanstack/react-query"
import { useState } from "react"
import { accountCall, type FactorSetup, type RecoveryCodes as Codes } from "@/lib/accounts"
import { Failed } from "@/components/error-reference"
import { AuthenticatorCode } from "@/components/authenticator-code"
import { CodeField } from "@/components/code-field"
import { RecoveryCodes } from "@/components/recovery-codes"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"

/** Scan, enter a code to confirm, then keep the recovery codes: at the first sign-in and from the account page. */
export function SecondFactorSetup({ onDone }: { onDone: () => void }) {
  // Asked once per opening: a second request would replace the key on screen.
  const setup = useQuery({
    queryKey: ["second-factor-setup"],
    queryFn: () => accountCall<FactorSetup>("POST", "second-factor/setup"),
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })
  const [code, setCode] = useState("")
  const confirm = useMutation({ mutationFn: () => accountCall<Codes>("POST", "second-factor/setup/confirm", { code }) })

  if (confirm.data)
    return (
      <div className="flex flex-col gap-4">
        <p className="text-sm text-muted-foreground">Save these recovery codes. They are not shown again.</p>
        <RecoveryCodes codes={confirm.data.recovery_codes} />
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
        confirm.mutate()
      }}
    >
      <p className="text-sm text-balance text-muted-foreground">Scan with an authenticator app, or type the key.</p>
      {setup.data ? (
        <AuthenticatorCode secret={setup.data.secret} uri={setup.data.otpauth_url} />
      ) : setup.isError ? (
        <Failed error={setup.error} />
      ) : (
        <Skeleton className="size-48 self-center" />
      )}
      <CodeField value={code} onChange={setCode} error={confirm.error} />
      <Failed error={confirm.error} />
      <Button type="submit" size="lg" disabled={!setup.data || confirm.isPending}>
        {confirm.isPending ? "Confirming…" : "Confirm"}
      </Button>
    </form>
  )
}
