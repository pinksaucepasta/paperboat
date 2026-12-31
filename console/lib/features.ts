"use client"

import { clientConfigQuery, useApiQuery } from "@/lib/api"
import { useLastCount } from "@/lib/last-count"

/** What the hosted service has (shared/serverfeature): what a browser that was never here is shown until the list is read. */
const hosted = new Set(["billing", "team_sso", "team_scim", "audit_streams", "github", "mail"])

/**
 * Whether this server has an optional thing (shared/serverfeature, `features` of GET /v1/client-configuration). Pages
 * show or offer it only when its name is here; nothing asks whether a server is self-hosted. Until the list is read, it is
 * what this browser was told the last time, so a page does not gain or lose a part when the answer comes.
 */
export function useFeature(name: string): boolean {
  const has = useFeatures()?.includes(name)
  const last = useLastCount(`feature:${name}`, has === undefined ? undefined : Number(has))
  return has ?? (last === undefined ? hosted.has(name) : last === 1)
}

/** The server's list, undefined while it is not known: for what must wait rather than guess. */
export function useFeatures(): string[] | undefined {
  return useApiQuery(clientConfigQuery).data?.features
}
