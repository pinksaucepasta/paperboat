"use client"

import { clientConfigQuery, useApiQuery } from "@/lib/api"

/**
 * Whether this server has an optional thing (shared/serverfeature, `features` of GET /v1/client-configuration). Pages
 * show or offer it only when its name is here; nothing asks whether a server is self-hosted. Read with the session, so
 * it is known in the first HTML; false while it is not.
 */
export function useFeature(name: string): boolean {
  return useApiQuery(clientConfigQuery).data?.features.includes(name) ?? false
}

/** The server's list, undefined while it is not known: for what must wait rather than guess. */
export function useFeatures(): string[] | undefined {
  return useApiQuery(clientConfigQuery).data?.features
}
