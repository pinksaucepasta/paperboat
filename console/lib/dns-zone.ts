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

/** The zone at the DNS provider that holds `domain`; undefined until it is known, or when DNS does not say. */
export const useZone = (domain: string) => useQuery(zoneQuery(domain)).data ?? undefined

/** A record's name as a DNS provider asks for it: relative to the zone, "@" for the zone itself; whole without a zone. */
export function recordName(name: string, zone?: string): string {
  if (name === zone) return "@"
  return zone && name.endsWith(`.${zone}`) ? name.slice(0, -zone.length - 1) : name
}
