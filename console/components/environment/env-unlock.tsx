"use client"

import { LockSimpleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { unlockVault } from "@/lib/envvault/vault"
import { Button } from "@/components/ui/button"
import { EnvRecover } from "@/components/environment/env-recover"
import { FieldError } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * An inline card in place of what is encrypted: the password opens it inside this browser and is
 * cleared as soon as it is submitted. The rest of the page stays visible. `loading`: the
 * vault is still being read; typing works, unlocking waits.
 */
export function EnvUnlock({
  loading,
  title = "Your variables are encrypted. Unlock them to see and change them.",
}: {
  loading?: boolean
  /** What unlocking is for, elsewhere than on the variables. */
  title?: string
}) {
  const [password, setPassword] = useShellState("environment/env-unlock.tsx:password", "")
  const [recovering, setRecovering] = useShellState("environment/env-unlock.tsx:recovering", false)
  const client = useQueryClient()
  const unlock = useMutation({
    mutationFn: (secret: string) => unlockVault(secret),
    onSuccess: () => client.invalidateQueries({ queryKey: ["env-names"] }),
  })
  if (recovering) return <EnvRecover onCancel={() => setRecovering(false)} />
  return (
    <div className="flex flex-col gap-3 surface rounded-lg p-4 text-sm">
      <div className="flex flex-col gap-3 md:flex-row md:items-center">
        <div className="flex min-w-0 flex-1 items-start gap-3">
          <LockSimpleIcon className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
          <div className="flex flex-col gap-0.5">
            <span>{title}</span>
            <span className="text-muted-foreground">Your environment password never leaves this browser.</span>
          </div>
        </div>
        <form
          className="flex gap-2 md:w-96"
          onSubmit={(event) => {
            event.preventDefault()
            const secret = password
            setPassword("")
            if (secret) unlock.mutate(secret)
          }}
        >
          <Input
            type="password"
            name="vault-password"
            autoComplete="off"
            aria-label="Environment password"
            placeholder="Environment password"
            value={password}
            onChange={(event) => setPassword(event.target.value)}
            className="h-8 flex-1"
          />
          <Button type="submit" size="lg" disabled={loading || !password || unlock.isPending}>
            {unlock.isPending ? "Unlocking…" : "Unlock"}
          </Button>
        </form>
      </div>
      {unlock.isError && (
        <FieldError>
          <ErrorMessage error={unlock.error} />
        </FieldError>
      )}
      <Button
        variant="link"
        className="h-auto self-start p-0 text-muted-foreground"
        onClick={() => setRecovering(true)}
      >
        Forgot password? Use your recovery code
      </Button>
    </div>
  )
}
