"use client"

import { queryOptions, useQuery } from "@tanstack/react-query"
import { send } from "@/lib/api"

const zoneQuery = (domain: string) =>
  queryOptions({
    queryKey: ["dns-zone", domain],
    queryFn: async ({ signal }) => {
      const response = await send(`/api/dns-zone?${new URLSearchParams({ domain })}`, { signal })
      if (!response.ok) throw new Error(`DNS zone lookup answered ${response.status}`)
      return ((await response.json()) as { data: { zone?: string } }).data.zone ?? null
    },
    staleTime: Infinity,
    retry: false,
  })

/** The zone at the DNS provider that holds `domain`: undefined while it is looked up, null when DNS does not say. */
export const useZone = (domain: string) => {
  const { data, isPending } = useQuery(zoneQuery(domain))
  return isPending ? undefined : (data ?? null)
}
