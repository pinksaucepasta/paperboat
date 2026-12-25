"use client"

import { useEffect, useSyncExternalStore } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { LockSimpleIcon } from "@phosphor-icons/react"
import { displayRequestFiles, liveNamesOf, storedNames, type InboxRequest, type NamedSend } from "@/lib/files"
import { useWorkspace } from "@/lib/api"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

const storedNamesKey = ["stored-names"] as const

/**
 * A request's file name line: the first name and "and N more". Paperboat has only the number of files: the account's own
 * machine names a live request's, and "Encrypted file(s)" with a lock is a stored one, which names them on the receiving
 * machine, and here while ENV is unlocked and this account holds a grant; locking drops them.
 */
export function RequestFileName({ request }: { request: NamedSend }) {
  const unlocked = useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)
  const queryClient = useQueryClient()
  const workspace = useWorkspace()
  const sealed = request.stored
  const names = useQuery({
    // The sender posts the grants before it marks the upload done: a lookup made earlier finds none and must not stick.
    queryKey: [...storedNamesKey, request.request_id, request.manifest_digest, request.stored_uploaded],
    queryFn: () => storedNames([request as InboxRequest]),
    enabled: unlocked && sealed,
    staleTime: Infinity,
    retry: false,
  })
  const live = useQuery({
    queryKey: ["live-names", request.request_id],
    queryFn: () => liveNamesOf(request, workspace!.id),
    enabled: Boolean(workspace) && Boolean(request.phone || request.sealed_manifest) && !sealed,
    staleTime: Infinity,
    refetchInterval: (query) => (query.state.data ? false : 60_000), // its machine may be back
    retry: false,
  })
  useEffect(() => {
    if (!unlocked) queryClient.removeQueries({ queryKey: storedNamesKey })
  }, [unlocked, queryClient])
  const shown = displayRequestFiles(
    request,
    (sealed ? unlocked && names.data?.[request.request_id] : live.data) || undefined,
  )
  // A failed name lookup is not the same as a sealed name that is simply not shown: say the names are unavailable.
  const failed = sealed && names.isError
  const { title, more, encrypted } = failed ? { ...shown, title: "File names unavailable", more: 0 } : shown
  return (
    <span className="flex min-w-0 items-center gap-1.5">
      <span className="truncate">
        <span className="font-medium">{title}</span>
        {more > 0 && ` and ${more} more`}
      </span>
      {encrypted && (
        <Tooltip>
          <TooltipTrigger
            className="inline-flex shrink-0 rounded-sm text-muted-foreground outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
            aria-label="The name is end-to-end encrypted"
          >
            <LockSimpleIcon aria-hidden className="size-3.5" />
          </TooltipTrigger>
          <TooltipContent side="top">
            The name is end-to-end encrypted. It shows on the receiving machine, and here while ENV is unlocked.
          </TooltipContent>
        </Tooltip>
      )}
    </span>
  )
}
