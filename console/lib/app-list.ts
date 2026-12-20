"use client"

import { queryOptions } from "@tanstack/react-query"
import { cursorPage } from "@/lib/cursor-pages"
import { MACHINE_PRESENCE_POLL_MS, type App } from "@/lib/api"
import { queryKeys, keepWithinWorkspace } from "@/lib/query-keys"

/**
 * The first page of the account's signed-in apps (phones, TVs), last seen first, searched and counted by the
 * server; they are rows of the Devices list. Online state changes show within 3 s while the page is visible.
 */
export const appListQuery = (workspace: string, text: string) =>
  queryOptions({
    queryKey: queryKeys.appList(workspace, text),
    queryFn: ({ signal }) => cursorPage<App>("apps", { workspace, ...(text && { q: text }) }, 1, signal),
    placeholderData: keepWithinWorkspace(workspace),
    refetchInterval: MACHINE_PRESENCE_POLL_MS,
    refetchIntervalInBackground: false,
  })
