"use client"

import { FingerprintIcon, KeyIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import {
  answerPasskeyOffer,
  makePasskey,
  passkeysQuery,
  usePasskeyChange,
  usePasskeySupport,
} from "@/lib/envvault/passkeys"
import { newRecoveryCode, setUpVault } from "@/lib/envvault/protection"
import { Button } from "@/components/button"
import { NamePasskey } from "@/components/environment/env-passkeys"
import { PasswordForm, RecoveryCodeStep } from "@/components/environment/env-recovery-code"
import { ErrorMessage } from "@/components/error-reference"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { FieldError } from "@/components/ui/field"
import { useShellState } from "@/lib/use-shell-state"

/**
 * No vault yet: a password and a recovery code create one in this browser, the same vault `pb env init` makes. It is ready
 * then; a browser that can do it offers a passkey as the last step. `onSettingUp`: from the code to the end, so what holds
 * this does not leave when the vault opens.
 */
export function EnvVaultSetup({ onSettingUp, onDone }: { onSettingUp?: (on: boolean) => void; onDone?: () => void }) {
  const client = useQueryClient()
  const support = usePasskeySupport()
  const [made, setMade] = useShellState<{ password: string; code: string }>("environment/env-vault-setup.tsx:made")
  const [created, setCreated] = useState(false)
  const prepare = useMutation({
    mutationFn: async (password: string) => ({ password, code: await newRecoveryCode() }),
    onSuccess: (next) => {
      onSettingUp?.(true)
      setMade(next)
    },
  })
  const finish = () => {
    onSettingUp?.(false)
    onDone?.()
  }
  const create = useMutation({
    mutationFn: () => {
      // The offer is this step's: the bell does not make it at the same time.
      if (support === "yes") client.setQueryData(passkeysQuery.queryKey, { passkeys: [], offer_answered: true })
      return setUpVault(made!.password, made!.code)
    },
    onSuccess: async () => {
      if (support === "yes") setCreated(true)
      await Promise.all([
        client.invalidateQueries({ queryKey: ["env-names"] }),
        client.invalidateQueries({ queryKey: ["env-vault"] }),
      ])
      if (support !== "yes") finish()
    },
  })
  if (created) return <PasskeyStep password={made!.password} onDone={finish} />
  return (
    <Empty className="py-16 in-[[role=dialog]]:p-0">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <KeyIcon />
        </EmptyMedia>
        <EmptyTitle>{made ? "Save your recovery code" : "Choose an environment password"}</EmptyTitle>
        <EmptyDescription>
          {made
            ? "It opens your variables and recordings if you forget the password."
            : "It encrypts your variables and recordings. Paperboat can’t read them or reset it."}
        </EmptyDescription>
      </EmptyHeader>
      <div className="mx-auto flex w-full max-w-md flex-col gap-2 text-left">
        {made ? (
          <RecoveryCodeStep
            code={made.code}
            confirmLabel="Finish"
            pending={create.isPending}
            error={create.error}
            onConfirm={() => create.mutate()}
            onCancel={() => {
              onSettingUp?.(false)
              setMade(undefined)
            }}
          />
        ) : (
          <PasswordForm
            submitLabel="Continue"
            pendingLabel="Continuing…"
            pending={prepare.isPending}
            error={prepare.error}
            onSubmit={(password) => prepare.mutate(password)}
          />
        )}
      </div>
    </Empty>
  )
}

/** The vault exists and is open: a passkey beside its password, or not. */
function PasskeyStep({ password, onDone }: { password: string; onDone: () => void }) {
  const make = useMutation({ mutationFn: () => makePasskey(password) })
  const skip = usePasskeyChange(answerPasskeyOffer)
  return (
    <Empty className="py-16 in-[[role=dialog]]:p-0">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <FingerprintIcon />
        </EmptyMedia>
        <EmptyTitle>{make.data ? "Name your passkey" : "Add a passkey"}</EmptyTitle>
        {!make.data && (
          <EmptyDescription>
            Unlock with your fingerprint, face or security key. Your password still works.
          </EmptyDescription>
        )}
      </EmptyHeader>
      <div className="mx-auto flex w-full max-w-md flex-col gap-2 text-left">
        {make.data ? (
          <NamePasskey passkey={make.data} onDone={onDone} onCancel={() => make.reset()} />
        ) : (
          <>
            {make.error && (
              <FieldError className="text-center">
                <ErrorMessage error={make.error} />
              </FieldError>
            )}
            <div className="flex justify-center gap-2">
              <Button
                variant="outline"
                size="lg"
                disabled={make.isPending}
                onClick={() => {
                  skip.mutate()
                  onDone()
                }}
              >
                Not now
              </Button>
              <Button size="lg" disabled={make.isPending} onClick={() => make.mutate()}>
                {make.isPending ? "Adding…" : "Add passkey"}
              </Button>
            </div>
          </>
        )}
      </div>
    </Empty>
  )
}
