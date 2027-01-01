"use client"

import { useQueryClient } from "@tanstack/react-query"
import { DomainList } from "@/components/domains/domain-list"
import { act, useApiQuery, useCan, type Data, type Schemas } from "@/lib/api"
import { domainsRefresh, type Domain } from "@/lib/domains"

const path = "/v1/admin/private-domains"
const of = (id: string, action = "") => `${path}/${encodeURIComponent(id)}${action}`
const noZone = () => undefined

/** The domains every workspace's machine names work under: the server's own and those added here. */
export function PrivateDomains() {
  const client = useQueryClient()
  const list = useApiQuery<{ items: Domain[] }>(["private-domains"], path, (data) => domainsRefresh(data?.items))
  const configuration = useApiQuery<Data<"/v1/client-configuration">>(
    ["client-configuration"],
    "/v1/client-configuration",
    undefined,
    Infinity,
  )
  const own = configuration.data?.local_access_base_domain
  // The server's own domain is the first row: the others wait for it.
  const pending = list.isPending || configuration.isPending
  return (
    <DomainList
      title="Private access domains"
      domains={{
        manage: useCan("admin"),
        purposes: ["private"],
        list: { ...list, data: pending ? undefined : list.data?.items, isPending: pending },
        useZone: noZone,
        add: (hostname, purpose) =>
          act<Schemas["WorkspaceDomain"]>("POST", path, "private-domains", { hostname, purpose }),
        check: (id) => act("POST", of(id, "/check"), id),
        remove: (id) => act("DELETE", of(id), id),
        refresh: () => client.invalidateQueries({ queryKey: ["private-domains"] }),
        server: own
          ? { hostname: own, makeDefault: (id) => act("POST", of(id || "server", "/default"), id || "server") }
          : undefined,
      }}
      empty="None yet."
    />
  )
}
