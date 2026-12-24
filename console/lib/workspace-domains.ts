"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, apiAction, type Data } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"

/*
 * Domains added to the workspace (GET/POST /v1/domains), each for one purpose. Tunnels: verified once by its
 * _acme-challenge CNAME; then any name one level under it can be used by tunnels,
 * with HTTPS from the domain's one wildcard certificate. Private: the workspace's machines answer under it, on its own
 * computers and phones only; there is no public certificate.
 */

export type WorkspaceDomain = Data<"/v1/domains">["items"][number]

const path = (workspace: string, id?: string, suffix = "") =>
  `domains${id ? `/${encodeURIComponent(id)}${suffix}` : ""}?workspace=${encodeURIComponent(workspace)}`

const settling = (domain: WorkspaceDomain) =>
  domain.state === "pending_dns" || domain.certificate.state === "pending" || domainStatus(domain).tone === "wait"

const lacksRegion = (domain: WorkspaceDomain) =>
  domain.records.some((record) => record.purpose === "region_routing" && record.record_status !== "verified")

export const workspaceDomainsQuery = (workspace: string) =>
  queryOptions({
    queryKey: queryKeys.workspaceDomains(workspace),
    queryFn: async ({ signal }) => (await api<Data<"/v1/domains">>(path(workspace), { signal })).items,
    // Fast while DNS or the certificate is on its way, slow once everything is settled. A region's record is looked up every 30 s
    // while somebody reads the list without it.
    refetchInterval: (query) =>
      query.state.data?.some(settling) ? 5_000 : query.state.data?.some(lacksRegion) ? 30_000 : 60_000,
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

export type Tone = "ok" | "wait" | "bad"

/** Whether a certificate with this end still serves. */
export const stillValid = (ends: string | undefined) => Boolean(ends && Date.parse(ends) > Date.now())

/** A domain's state in a few words: DNS first, then the certificate. */
export function domainStatus(domain: WorkspaceDomain): { tone: Tone; label: string } {
  if (domain.state === "failed") return { tone: "bad", label: "DNS record not found" }
  if (domain.state === "pending_dns")
    return domain.dns_failure?.code === "wrong_record"
      ? { tone: "bad", label: "DNS record points elsewhere" }
      : { tone: "wait", label: "Waiting for DNS" }
  const names = domain.records.find((record) => record.purpose === "private_access")?.record_status
  if (names === "wrong_address") return { tone: "bad", label: "DNS record points elsewhere" }
  if (names && names !== "verified") return { tone: "wait", label: "Waiting for DNS" }
  const { state, failure, expires_at } = domain.certificate
  if (failure && stillValid(expires_at)) return { tone: "bad", label: "Renewal failed" }
  if (state === "failed" || (failure && expires_at)) return { tone: "bad", label: "Certificate failed" }
  if (domain.certificate.state === "pending") return { tone: "wait", label: "Getting a certificate" }
  return { tone: "ok", label: "Ready" }
}

/** The domains a tunnel hostname can use: verified ones. */
export const usableDomains = (domains: WorkspaceDomain[] | undefined) =>
  (domains ?? [])
    .filter((domain) => domain.purpose === "tunnels" && domain.state === "verified")
    .map((domain) => domain.hostname)
