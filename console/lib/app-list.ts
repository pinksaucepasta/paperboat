"use client"

import { queryOptions } from "@tanstack/react-query"
import { cursorPage } from "@/lib/cursor-pages"
import { MACHINE_PRESENCE_POLL_MS, type App } from "@/lib/api"
import { queryKeys, keepWithinWorkspace } from "@/lib/query-keys"

/**
 * One page of the account's signed-in apps (phones, TVs), last seen first, searched and counted by the server.
 * Online state changes show within 3 s while the Apps tab is on screen (`poll`); behind another tab the list is
 * fetched once, for the tab's count.
 */
export const appListQuery = (workspace: string, text: string, page: number, poll: boolean) =>
  queryOptions({
    queryKey: queryKeys.appList(workspace, text, page),
    queryFn: ({ signal }) => cursorPage<App>("apps", { workspace, ...(text && { q: text }) }, page, signal),
    placeholderData: keepWithinWorkspace(workspace),
    refetchInterval: poll ? MACHINE_PRESENCE_POLL_MS : false,
    refetchIntervalInBackground: false,
  })
