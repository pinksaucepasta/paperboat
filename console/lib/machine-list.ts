"use client"

import { queryOptions } from "@tanstack/react-query"
import { cursorPage } from "@/lib/cursor-pages"
import { MACHINE_PRESENCE_POLL_MS, type Machine } from "@/lib/api"
import { queryKeys, keepWithinWorkspace } from "@/lib/query-keys"
import type { Filters } from "@/lib/machine-filter"

/** The search box's filters as GET /v1/machines takes them (PQ-04 C1). */
function serverFilters(filters: Filters): Record<string, string> {
  return {
    ...(filters.status && { state: filters.status }),
    ...(filters.os && { platform: filters.os }),
    ...(filters.tag && { tag: filters.tag }),
    ...(filters.owner && { owner: filters.owner === "me" ? "mine" : "shared" }),
  }
}

/** The Machines page's tabs: machines added directly, and machines added through recipes. */
export type MachineSource = "direct" | "recipe"

/**
 * One page of the workspace's machines in name order, searched, filtered and counted by the
 * server; only the page on screen is loaded and refreshed. Revoked machines appear only when the
 * Status filter asks for them (the server's default leaves them out).
 */
export const machineListQuery = (workspace: string, text: string, filters: Filters, page: number, source?: MachineSource) =>
  queryOptions({
    queryKey: queryKeys.machineList(workspace, text, filters, page, source),
    queryFn: async ({ signal }) =>
      // No machine is a phone; the server knows only its machines' systems.
      filters.os === "phone" ? { items: [], total: 0, page: 1 } : cursorPage<Machine>(
        "machines",
        { workspace, ...(text && { q: text }), ...serverFilters(filters), ...(source && { source }) },
        page,
        signal,
      ),
    placeholderData: keepWithinWorkspace(workspace),
    // Presence changes show within 3 s while the page is visible; hidden tabs never poll
    // (refetchIntervalInBackground stays off). Live push: WHITEBOARD "Console live machine presence".
    refetchInterval: MACHINE_PRESENCE_POLL_MS,
    refetchIntervalInBackground: false,
  })
