"use client"

import { OneTimeSecret } from "@/components/one-time-secret"
import { Button } from "@/components/button"
import { Field, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/** A recovery code is shown once: copy or download it, confirm it is saved, then the change is published. */
export function RecoveryCodeStep({
  code,
  note,
  confirmLabel,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  code: string
  /** What this code replaces, when something does. */
  note?: string
  confirmLabel: string
  pending?: boolean
  error?: Error | null
  onConfirm: () => void
  onCancel: () => void
}) {
  return (
    <OneTimeSecret
      secrets={[{ value: code, copyLabel: "Copy recovery code", file: "paperboat-recovery-code.txt", wrap: true }]}
      action={confirmLabel}
      onDone={onConfirm}
      onCancel={onCancel}
      pending={pending}
      error={
        error && (
          <FieldError>
            <ErrorMessage error={error} />
          </FieldError>
        )
      }
    >
      <p className="text-sm text-muted-foreground">Keep it somewhere safe.{note && ` ${note}`}</p>
    </OneTimeSecret>
  )
}

/**
 * A new password typed twice. `children` are further fields above it; `ready` gates the submit for
 * them. The password is handed to `onSubmit` and cleared from the form at once.
 */
export function PasswordForm({
  children,
  submitLabel,
  pendingLabel,
  pending,
  error,
  ready = true,
  onSubmit,
  onCancel,
}: {
  children?: React.ReactNode
  submitLabel: string
  pendingLabel: string
  pending?: boolean
  error?: Error | null
  ready?: boolean
  onSubmit: (password: string) => void
  onCancel?: () => void
}) {
  const [password, setPassword] = useShellState("environment/env-recovery-code.tsx:password", "")
  const [confirm, setConfirm] = useShellState("environment/env-recovery-code.tsx:confirm", "")
  const mismatch = confirm !== "" && confirm !== password
  return (
    <form
      className="flex flex-col gap-3 text-sm"
      onSubmit={(event) => {
        event.preventDefault()
        if (!password || mismatch || confirm !== password || !ready) return
        const secret = password
        setPassword("")
        setConfirm("")
        onSubmit(secret)
      }}
    >
      {children}
      <Field className="gap-1.5">
        <FieldLabel htmlFor="vault-new-password">New password</FieldLabel>
        <Input
          id="vault-new-password"
          type="password"
          name="vault-new-password"
          autoComplete="new-password"
          value={password}
          onChange={(event) => setPassword(event.target.value)}
        />
      </Field>
      <Field className="gap-1.5">
        <FieldLabel htmlFor="vault-confirm-password">Confirm password</FieldLabel>
        <Input
          id="vault-confirm-password"
          type="password"
          name="vault-confirm-password"
          autoComplete="new-password"
          value={confirm}
          onChange={(event) => setConfirm(event.target.value)}
          aria-invalid={mismatch}
        />
        {mismatch && <FieldError>The passwords don’t match.</FieldError>}
      </Field>
      {error && (
        <FieldError>
          <ErrorMessage error={error} />
        </FieldError>
      )}
      <div className="flex justify-end gap-2">
        {onCancel && (
          <Button type="button" size="lg" variant="outline" disabled={pending} onClick={onCancel}>
            Cancel
          </Button>
        )}
        <Button type="submit" size="lg" disabled={pending || !password || confirm !== password || !ready}>
          {pending ? pendingLabel : submitLabel}
        </Button>
      </div>
    </form>
  )
}
