"use client"

import { FingerprintIcon, LockSimpleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { unlockWithPasskey, usePasskeySupport, useVaultPasskeys } from "@/lib/envvault/passkeys"
import { unlockVault } from "@/lib/envvault/vault"
import { cn } from "@/lib/utils"
import { Button } from "@/components/button"
import { TextButton } from "@/components/text-button"
import { EnvRecover, unlockCard } from "@/components/environment/env-recover"
import { FieldError } from "@/components/ui/field"
import { Input } from "@/components/input"
import { ErrorMessage } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * In place of what is encrypted: the password opens it inside this browser and is
 * cleared as soon as it is submitted. With a passkey on the account that comes first; its prompt opens on the click. The rest of the page stays visible. `loading`: the
 * vault is still being read; typing works, unlocking waits.
 */
export function EnvUnlock({
  loading,
  title = "Unlock your variables to see and change them.",
}: {
  loading?: boolean
  /** What unlocking is for, elsewhere than on the variables. */
  title?: string
}) {
  const [password, setPassword] = useShellState("environment/env-unlock.tsx:password", "")
  const [recovering, setRecovering] = useShellState("environment/env-unlock.tsx:recovering", false)
  const client = useQueryClient()
  const passkeys = useVaultPasskeys(!loading)
  const support = usePasskeySupport()
  const offered = passkeys.known && support !== "no"
  const opened = () => client.invalidateQueries({ queryKey: ["env-names"] })
  const unlock = useMutation({ mutationFn: (secret: string) => unlockVault(secret), onSuccess: opened })
  // A closed prompt is no failure: the card is as it was.
  const passkey = useMutation({
    mutationFn: () => unlockWithPasskey(passkeys.data!.passkeys),
    onSuccess: (done) => (done ? opened() : undefined),
  })
  const pending = unlock.isPending || passkey.isPending
  const error = unlock.error ?? passkey.error
  if (recovering) return <EnvRecover onCancel={() => setRecovering(false)} />
  return (
    <div className={cn(unlockCard, loading && "in-data-[vault=open]:invisible")}>
      <div className="flex items-start gap-3">
        <LockSimpleIcon className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
        <span data-sentence>{title}</span>
      </div>
      {offered && (
        <Button
          size="lg"
          className="self-start"
          disabled={loading || !passkeys.data || pending}
          onClick={() => {
            unlock.reset()
            passkey.mutate()
          }}
        >
          <FingerprintIcon data-icon="inline-start" />
          {passkey.isPending ? "Unlocking…" : "Unlock with passkey"}
        </Button>
      )}
      <form
        className="flex max-w-md gap-2"
        onSubmit={(event) => {
          event.preventDefault()
          const secret = password
          setPassword("")
          passkey.reset()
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
          className="h-8 min-w-0 flex-1"
        />
        <Button
          type="submit"
          size="lg"
          variant={offered ? "outline" : "default"}
          disabled={loading || !password || pending}
        >
          {unlock.isPending ? "Unlocking…" : "Unlock"}
        </Button>
      </form>
      {error && (
        <FieldError>
          <ErrorMessage error={error} />
        </FieldError>
      )}
      <TextButton className="self-start text-muted-foreground" onClick={() => setRecovering(true)}>
        Forgot password? Use your recovery code
      </TextButton>
    </div>
  )
}
