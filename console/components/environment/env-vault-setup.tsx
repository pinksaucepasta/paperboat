"use client"

import { KeyIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { newRecoveryCode, setUpVault } from "@/lib/envvault/protection"
import { PasswordForm, RecoveryCodeStep } from "@/components/environment/env-recovery-code"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { useShellState } from "@/lib/use-shell-state"

/** No vault yet: a password and a recovery code create one in this browser, the same vault `pb env init` makes. */
export function EnvVaultSetup({ onDone }: { onDone?: () => void }) {
  const client = useQueryClient()
  const [made, setMade] = useShellState<{ password: string; code: string }>("environment/env-vault-setup.tsx:made")
  const prepare = useMutation({
    mutationFn: async (password: string) => ({ password, code: await newRecoveryCode() }),
    onSuccess: setMade,
  })
  const create = useMutation({
    mutationFn: () => setUpVault(made!.password, made!.code),
    onSuccess: async () => {
      await Promise.all([
        client.invalidateQueries({ queryKey: ["env-names"] }),
        client.invalidateQueries({ queryKey: ["env-vault"] }),
      ])
      onDone?.()
    },
  })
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
            onCancel={() => setMade(undefined)}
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
