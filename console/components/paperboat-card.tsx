"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, useApiQuery } from "@/lib/api"
import { Logo } from "@/components/logo"
import { StripedPanel } from "@/components/striped-panel"

const serverVersionQuery = queryOptions({
  queryKey: ["server-version"],
  queryFn: ({ signal }) => api<{ version: string }>("server-version", { signal }),
})

/** The overview's second card on a server without billing: thanks and its version, the mark drifting faintly behind. */
export function PaperboatCard() {
  const version = useApiQuery(serverVersionQuery).data?.version
  return (
    <StripedPanel className="flex min-h-37.5 min-w-0 flex-col gap-2 p-4 text-xs text-muted-foreground" data-paperboat-card>
      {/* Between the stripes and the text (globals.css `.bounce-*`). */}
      <div aria-hidden className="absolute inset-0 -z-5 overflow-hidden rounded-xl text-foreground opacity-6 [container-type:size] dark:opacity-7">
        <div className="bounce-x w-22.5">
          <div className="bounce-y h-13.5">
            <Logo className="block h-13.5 w-22.5" />
          </div>
        </div>
      </div>
      <span className="font-heading text-xl leading-7 font-semibold tracking-tight text-balance text-foreground sm:text-2xl">Thank you for choosing Paperboat</span>
      <span className="mt-auto h-4 truncate">{version && `Version ${version}`}</span>
    </StripedPanel>
  )
}
