"use client"

import { queryOptions, useQueries } from "@tanstack/react-query"
import { api, clientConfigQuery, useApiQuery, useWorkspace, type Data } from "@/lib/api"
import type { Service } from "@/lib/services"

/*
 * Machines and services answer as `<name>.<domain>` under several domains at once. The server lists a workspace's
 * (`machine_domains`), the one to show first; its local access domain, which every address it sends ends in, always works.
 */

/** The domains machine names end in, the one to show first. For a name still being typed; an address is `useAddresses`. */
export const useMachineDomains = (): string[] => useWorkspace()?.machine_domains ?? []

/** The domain every machine has a name under. */
export const useServerDomain = () => useApiQuery(clientConfigQuery).data?.local_access_base_domain

/** Whether a name leads to your computers: one with a DNS record of its own (www) leads where that says. */
const privateNameQuery = (name: string) =>
  queryOptions({
    queryKey: ["private-name", name],
    queryFn: async ({ signal }) =>
      (await api<Data<"/v1/private-names/{name}">>(`private-names/${encodeURIComponent(name)}`, { signal }))
        .points_to_computer,
    staleTime: 60 * 60_000,
    gcTime: 60 * 60_000,
    retry: false,
  })

/** The addresses of `host`, which ends in the server's local access domain: those shown before it, then itself; none until they are known. */
export function useAddresses(host: string): string[] {
  const all = useMachineDomains()
  const server = useServerDomain()
  const before = server ? all.slice(0, Math.max(all.indexOf(server), 0)) : []
  const names = host.slice(0, -(server?.length ?? 0) - 1)
  // `grafana.*`: a service on every machine, so there is no one name to ask about.
  const name = names.slice(names.lastIndexOf(".") + 1)
  const leadHere = useQueries({
    queries: before.map((domain) => ({
      ...privateNameQuery(`${name}.${domain}`),
      enabled: Boolean(name && name !== "*"),
    })),
  })
  if (!server || !names) return []
  if (name !== "*" && leadHere.some((query) => query.isPending)) return []
  return [
    ...before.filter((_, index) => name === "*" || leadHere[index].data).map((domain) => `${names}.${domain}`),
    host,
  ]
}

/** The addresses of a machine name, the one to show first; none until they are known. */
export function useMachineHostnames(alias: string): string[] {
  const server = useServerDomain()
  return useAddresses(server ? `${alias}.${server}` : "")
}

/** A service under the name to show and open. */
export function useShownService(service: Service): Service {
  return { ...service, fqdn: useAddresses(service.fqdn)[0] ?? service.fqdn }
}
