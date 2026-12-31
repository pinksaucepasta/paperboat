"use client"

import { queryOptions } from "@tanstack/react-query"
import { allPages, api, apiAction, type Data } from "@/lib/api"
import { domainsRefresh } from "@/lib/domains"
import { queryKeys } from "@/lib/query-keys"

/* The domains added to the workspace (GET/POST /v1/domains). */

export type WorkspaceDomain = Data<"/v1/domains">["items"][number]

const path = (workspace: string, id?: string, suffix = "") =>
  `domains${id ? `/${encodeURIComponent(id)}${suffix}` : ""}?workspace=${encodeURIComponent(workspace)}`

export const workspaceDomainsQuery = (workspace: string) =>
  queryOptions({
    queryKey: queryKeys.workspaceDomains(workspace),
    queryFn: ({ signal }) => allPages<WorkspaceDomain>("domains", { workspace }, signal),
    refetchInterval: (query) => domainsRefresh(query.state.data),
  })

export const addWorkspaceDomain = (workspace: string, hostname: string, purpose: WorkspaceDomain["purpose"]) =>
  api<WorkspaceDomain>(path(workspace), {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ hostname, purpose }),
  })

export const checkWorkspaceDomain = (workspace: string, id: string) =>
  api<WorkspaceDomain>(path(workspace, id, "/check"), { method: "POST" })

export const removeWorkspaceDomain = (workspace: string, id: string) =>
  apiAction(path(workspace, id), { method: "DELETE" })

/** The tunnels with a hostname of the workspace's own, each once. */
export const tunnelsWithOwnNames = (domains: Pick<WorkspaceDomain, "used_by">[] | undefined) => [
  ...new Map(
    (domains ?? []).flatMap((domain) =>
      domain.used_by.filter((use) => use.domain_binding_id).map((use) => [use.id, { id: use.id, name: use.name }]),
    ),
  ).values(),
]

/** The domains a tunnel hostname can use: verified ones. */
export const usableDomains = (domains: WorkspaceDomain[] | undefined) =>
  (domains ?? [])
    .filter((domain) => domain.purpose === "tunnels" && domain.state === "verified")
    .map((domain) => domain.hostname)
