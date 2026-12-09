"use client"

import { LockSimpleIcon } from "@phosphor-icons/react"
import { displayRequestFiles, type InboxRequest } from "@/lib/files"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/** A request's file name line: the first name and "and N more", or "Encrypted file(s)" with a lock for a stored request. */
export function RequestFileName({ request }: { request: InboxRequest }) {
  const { title, more, encrypted } = displayRequestFiles(request)
  return (
    <span className="flex min-w-0 items-center gap-1.5">
      <span className="truncate">
        <span className="font-medium">{title}</span>
        {more > 0 && ` and ${more} more`}
      </span>
      {encrypted && (
        <Tooltip>
          <TooltipTrigger
            render={<span className="inline-flex shrink-0 text-muted-foreground" />}
            aria-label="The name is end-to-end encrypted"
          >
            <LockSimpleIcon aria-hidden className="size-3.5" />
          </TooltipTrigger>
          <TooltipContent side="top">The name is end-to-end encrypted. It shows on the receiving machine.</TooltipContent>
        </Tooltip>
      )}
    </span>
  )
}
