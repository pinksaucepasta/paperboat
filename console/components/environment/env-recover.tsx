"use client"

import { LockSimpleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { lockVault } from "@/lib/envvault/crypto"
import { newRecoveryCode, recoverVault } from "@/lib/envvault/protection"
import { unlockVault } from "@/lib/envvault/vault"
import { PasswordForm, RecoveryCodeStep } from "@/components/environment/env-recovery-code"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { cn } from "@/lib/utils"
import { useShellState } from "@/lib/use-shell-state"

/**
 * The one form that opens the vault: a narrow block in the middle, as a sign-in page has. A dialog has a title of its own:
 * there the icon goes, and `inDialog` keeps the block's title only where it says something new.
 */
export function VaultForm({
  title,
  reason,
  inDialog = "hidden",
  className,
  children,
}: {
  title: string
  /** What unlocking is for, where the page does not say it. */
  reason?: string
  inDialog?: "hidden" | "shown"
  className?: string
  children: React.ReactNode
}) {
  return (
    <Empty className={cn("flex-none px-0 py-16 in-[[role*=dialog]]:p-0", className)}>
      <EmptyHeader className={reason || inDialog === "shown" ? undefined : "in-[[role*=dialog]]:hidden"}>
        <EmptyMedia variant="icon" className="in-[[role*=dialog]]:hidden">
          <LockSimpleIcon />
        </EmptyMedia>
        <EmptyTitle className={inDialog === "shown" ? undefined : "in-[[role*=dialog]]:hidden"}>{title}</EmptyTitle>
        {reason && <EmptyDescription>{reason}</EmptyDescription>}
      </EmptyHeader>
      <div className="flex w-full max-w-[22.5rem] flex-col gap-4 text-left">{children}</div>
    </Empty>
  )
}

/**
 * Forgot the environment password: the recovery code opens the vault in this browser, a new password and a
 * new recovery code replace both, and the old code stops working. Nothing is published until the new
 * code is saved.
 */
export function EnvRecover({ onCancel }: { onCancel: () => void }) {
  const client = useQueryClient()
  const [code, setCode] = useShellState("environment/env-recover.tsx:code", "")
  const [next, setNext] = useShellState<{ password: string; code: string }>("environment/env-recover.tsx:next")
  const cancel = () => {
    lockVault() // drops the keys the recovery code opened
    onCancel()
  }
  const check = useMutation({
    mutationFn: async (password: string) => {
      await unlockVault(code, "recovery")
      return { password, code: await newRecoveryCode() }
    },
    onSuccess: (checked) => {
      setCode("")
      setNext(checked)
    },
  })
  const finish = useMutation({
    mutationFn: () => recoverVault(next!.password, next!.code),
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: ["env-names"] }),
        client.invalidateQueries({ queryKey: ["env-vault"] }),
      ]),
  })
  return (
    <VaultForm title={next ? "Your new recovery code" : "Unlock with your recovery code"} inDialog="shown">
      {next ? (
        <RecoveryCodeStep
          code={next.code}
          note="The old code no longer works."
          confirmLabel="Finish"
          pending={finish.isPending}
          error={finish.error}
          onConfirm={() => finish.mutate()}
          onCancel={cancel}
        />
      ) : (
        <PasswordForm
          submitLabel="Continue"
          pendingLabel="Continuing…"
          pending={check.isPending}
          error={check.error}
          ready={code.trim() !== ""}
          onSubmit={(password) => check.mutate(password)}
          onCancel={cancel}
        >
          <Field className="gap-1.5">
            <FieldLabel htmlFor="vault-recovery-code">Recovery code</FieldLabel>
            <Input
              id="vault-recovery-code"
              name="vault-recovery-code"
              autoComplete="off"
              spellCheck={false}
              className="font-mono"
              value={code}
              onChange={(event) => setCode(event.target.value)}
            />
          </Field>
        </PasswordForm>
      )}
    </VaultForm>
  )
}
