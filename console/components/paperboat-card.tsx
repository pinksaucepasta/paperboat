"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, useApiQuery } from "@/lib/api"
import { skyAt } from "@/lib/sky"
import { useNow } from "@/lib/use-now"
import { Logo } from "@/components/logo"
import { StripedPanel } from "@/components/striped-panel"

const serverVersionQuery = queryOptions({
  queryKey: ["server-version"],
  queryFn: ({ signal }) => api<{ version: string }>("server-version", { signal }),
})

/** The overview's second card on a server without billing: thanks and its version over a sea the boat sails on. */
export function PaperboatCard() {
  const version = useApiQuery(serverVersionQuery).data?.version
  const now = useNow(60_000)
  // The server does not know the viewer's hour (`now` is 0 there and while hydrating), so it paints no sky.
  if (!now) return <StripedPanel className="min-h-37.5" />
  return (
    <div className="sky relative min-h-37.5 min-w-0 overflow-hidden rounded-xl p-4 text-white" data-sky={skyAt(new Date(now).getHours())} data-paperboat-card>
      <p className="relative text-xl leading-6 font-semibold tracking-tight">
        Thank you for
        <br />
        choosing Paperboat
      </p>
      <p className="relative mt-1.5 h-4.5 truncate text-xs opacity-75">{version && `Version ${version}`}</p>
      <div aria-hidden>
        <div className="sky-wave sky-wave-a" />
        <div className="sky-sail">
          <Logo className="absolute top-0 left-0 h-6 w-10" />
          <Logo className="absolute top-0 left-0 h-6 w-10" />
        </div>
        <div className="sky-wave sky-wave-d" />
      </div>
    </div>
  )
}
