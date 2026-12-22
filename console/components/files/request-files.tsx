"use client"

import { useEffect, useSyncExternalStore } from "react"
import { useQuery, useQueryClient } from "@tanstack/react-query"
import { LockSimpleIcon } from "@phosphor-icons/react"
import { displayRequestFiles, storedNames, type InboxRequest } from "@/lib/files"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

const storedNamesKey = ["stored-names"] as const

/**
 * A request's file name line: the first name and "and N more", or "Encrypted file(s)" with a lock for a stored request.
 * While ENV is unlocked, a stored request this account holds a grant for shows its names; locking drops them.
 */
export function RequestFileName({ request }: { request: InboxRequest }) {
  const unlocked = useSyncExternalStore(subscribeVaultLock, vaultUnlocked, () => false)
  const queryClient = useQueryClient()
  const sealed = Boolean(request.sealed_manifest) && !request.files?.length
  const names = useQuery({
    // The sender posts the grants before it marks the upload done: a lookup made earlier finds none and must not stick.
    queryKey: [...storedNamesKey, request.request_id, request.manifest_digest, request.stored_uploaded],
    queryFn: () => storedNames([request]),
    enabled: unlocked && sealed,
    staleTime: Infinity,
    retry: false,
  })
  useEffect(() => {
    if (!unlocked) queryClient.removeQueries({ queryKey: storedNamesKey })
  }, [unlocked, queryClient])
  const shown = displayRequestFiles(request, unlocked ? names.data?.[request.request_id] : undefined)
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
