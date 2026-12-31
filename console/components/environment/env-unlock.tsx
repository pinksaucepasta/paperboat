"use client"

import { FingerprintIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { unlockWithPasskey, usePasskeySupport, useVaultPasskeys } from "@/lib/envvault/passkeys"
import { unlockVault } from "@/lib/envvault/vault"
import { Button } from "@/components/button"
import { TextButton } from "@/components/text-button"
import { EnvRecover, VaultForm } from "@/components/environment/env-recover"
import { TextField } from "@/components/fields"
import { Separator } from "@/components/ui/separator"
import { Failed } from "@/components/error-reference"
import { useShellState } from "@/lib/use-shell-state"

/**
 * In place of what is encrypted: the password opens it inside this browser and is cleared as soon as it is submitted. With
 * a passkey on the account that comes first; its prompt opens on the click. The rest of the page stays visible.
 * `loading`: the vault is still being read; typing works, unlocking waits.
 */
export function EnvUnlock({
  loading,
  reason,
}: {
  loading?: boolean
  /** What unlocking is for, elsewhere than on the variables. */
  reason?: string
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
    <VaultForm
      title="Unlock your variables"
      reason={reason}
      className={loading ? "in-data-[vault=open]:invisible" : undefined}
    >
      {offered && (
        <>
          <Button
            size="lg"
            disabled={loading || !passkeys.data || pending}
            onClick={() => {
              unlock.reset()
              passkey.mutate()
            }}
          >
            <FingerprintIcon data-icon="inline-start" />
            {passkey.isPending ? "Unlocking…" : "Unlock with passkey"}
          </Button>
          <div className="flex items-center gap-3 text-xs text-muted-foreground">
            <Separator className="flex-1" />
            or
            <Separator className="flex-1" />
          </div>
        </>
      )}
      <form
        className="flex flex-col gap-4"
        onSubmit={(event) => {
          event.preventDefault()
          const secret = password
          setPassword("")
          passkey.reset()
          if (secret) unlock.mutate(secret)
        }}
      >
        <TextField
          label="Environment password"
          type="password"
          name="vault-password"
          autoComplete="current-password"
          value={password}
          onChange={setPassword}
        />
        <Failed error={error} />
        <Button
          type="submit"
          size="lg"
          variant={offered ? "outline" : "default"}
          disabled={loading || !password || pending}
        >
          {unlock.isPending ? "Unlocking…" : "Unlock"}
        </Button>
      </form>
      <TextButton
        className="self-center text-sm text-muted-foreground hover:text-foreground hover:underline"
        onClick={() => setRecovering(true)}
      >
        Forgot password?
      </TextButton>
    </VaultForm>
  )
}
