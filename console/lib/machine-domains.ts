"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, clientConfigQuery, useApiQuery, useWorkspace, type Data } from "@/lib/api"
import type { Service } from "@/lib/services"

/*
 * Machines and services answer as `<name>.<domain>` under Paperboat's local access domain, and under the workspace's own
 * domain for private access once its DNS leads to your computers. The own one is shown first; the other always works too.
 */

/** The domains machine names end in, the one to show first. For a name still being typed; an address is `useAddresses`. */
export function useMachineDomains(): string[] {
  const primary = useApiQuery(clientConfigQuery).data?.local_access_base_domain
  const workspace = useWorkspace()
  const own = workspace?.private_domain_ready ? workspace.private_domain : undefined
  return primary ? (own ? [own, primary] : [primary]) : []
}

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

/** Every address of `host`, which ends in Paperboat's local access domain; none until they are known. */
export function useAddresses(host: string): string[] {
  const domains = useMachineDomains()
  const own = domains.length > 1 ? domains[0] : undefined
  const names = host.slice(0, -(domains.at(-1)?.length ?? 0) - 1)
  // `grafana.*`: a service on every machine, so there is no one name to ask about.
  const name = names.slice(names.lastIndexOf(".") + 1)
  const leadsHere = useApiQuery({
    ...privateNameQuery(`${name}.${own}`),
    enabled: Boolean(own && name && name !== "*"),
  })
  if (!domains.length || !names) return []
  if (!own) return [host]
  if (name !== "*" && leadsHere.isPending) return []
  return name === "*" || leadsHere.data ? [`${names}.${own}`, host] : [host]
}

/** Every address a machine name has; none until they are known. */
export function useMachineHostnames(alias: string): string[] {
  const primary = useMachineDomains().at(-1)
  return useAddresses(primary ? `${alias}.${primary}` : "")
}

/** A service under the name to show and open. */
export function useShownService(service: Service): Service {
  return { ...service, fqdn: useAddresses(service.fqdn)[0] ?? service.fqdn }
}
