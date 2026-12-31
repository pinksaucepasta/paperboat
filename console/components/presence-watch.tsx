"use client"

import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query"
import { usePathname } from "next/navigation"
import { useEffect, useSyncExternalStore } from "react"
import { toast } from "sonner"
import { machineQuery } from "@/lib/api"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import { presenceMatters, watchPresence } from "@/lib/presence"
import { followPresence, quiet } from "@/lib/presence-live"
import { queryKeys } from "@/lib/query-keys"

/** Tells presence (lib/presence.ts) when a page opens and when the tab is back. Renders nothing. */
export function PresenceWatch() {
  const client = useQueryClient()
  const pathname = usePathname()
  useEffect(() => watchPresence(client), [client])
  useEffect(() => followPresence(client), [client])
  useEffect(presenceMatters, [pathname])
  useEnvDelivery(client)
  return null
}

/** While the variables are unlocked, new machines get theirs: once now, and after each change the server tells of. */
function useEnvDelivery(client: QueryClient) {
  const unlocked = useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)
  const { data: generation } = useQuery<string>({ queryKey: queryKeys.presence, enabled: false })
  useEffect(() => {
    if (!unlocked) return
    const left = new AbortController()
    void (async () => {
      await quiet(client, left.signal)
      if (left.signal.aborted) return
      const { deliverMissing } = await import("@/lib/envvault/deliver")
      const { given } = await deliverMissing()
      if (given.length === 0) return
      const name =
        given.length > 1
          ? `${given.length} machines`
          : await client.fetchQuery(machineQuery(given[0])).then(
              (machine) => machine.alias,
              () => "A machine",
            )
      toast.success(`${name} now ${given.length > 1 ? "have" : "has"} your ENV`)
    })().catch(() => undefined) // the page's code could not load: the next change tries again
    return () => left.abort()
  }, [client, unlocked, generation])
}
