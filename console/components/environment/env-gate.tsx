"use client"

import { useState, useSyncExternalStore } from "react"
import { meQuery, useApiQuery, useWorkspace } from "@/lib/api"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import { readVault } from "@/lib/envvault/vault"
import { EnvUnlock } from "@/components/environment/env-unlock"
import { EnvVaultSetup } from "@/components/environment/env-vault-setup"
import { LoadError } from "@/components/load-error"

export const useUnlocked = () => useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)

/** The account's encrypted vault as the server holds it; null before it is set up. */
export const useVault = () =>
  useApiQuery({ queryKey: ["env-vault"], queryFn: ({ signal }) => readVault(signal), staleTime: 0 })

/**
 * What stands in for encrypted content until it can be read: setup before there is a password, the unlock card while
 * locked. `children` mount only once the variables are unlocked, and setup has ended: it goes on after the vault exists.
 */
export function EnvGate({
  reason,
  onSettingUp,
  children,
}: {
  /** What unlocking is for, where the page or dialog does not say it. */
  reason?: string
  onSettingUp?: (on: boolean) => void
  children: React.ReactNode
}) {
  const [settingUp, setSettingUp] = useState(false)
  const workspace = useWorkspace()
  const me = useApiQuery(meQuery)
  const unlocked = useUnlocked()
  const vault = useVault()
  const setup = (
    <EnvVaultSetup
      onSettingUp={(on) => {
        setSettingUp(on)
        onSettingUp?.(on)
      }}
    />
  )
  if (settingUp) return setup
  if (workspace && me.data && unlocked && vault.data !== null) return children
  // Until it is known to be locked it loads as the unlock card (typing works, Unlock waits), in the static shell too,
  // before the session is known. In a browser where it is open the card is not shown (app/layout.tsx).
  if (!workspace || !me.data || vault.isPending) return unlocked ? null : <EnvUnlock loading reason={reason} />
  // Only before the first answer: a refetch that fails (focus, a 429) must not replace a form being typed in.
  if (vault.isError && vault.data === undefined) {
    return (
      <LoadError
        what="your variables"
        error={vault.error}
        retry={() => vault.refetch()}
        instead={<EnvUnlock loading reason={reason} />}
      />
    )
  }
  if (!vault.data) return setup
  return <EnvUnlock reason={reason} />
}
