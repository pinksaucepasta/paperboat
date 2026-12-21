"use client"

import { queryOptions } from "@tanstack/react-query"
import { cursorPage } from "@/lib/cursor-pages"
import { type App } from "@/lib/api"
import { queryKeys, keepWithinWorkspace } from "@/lib/query-keys"

/**
 * The first page of the account's signed-in apps (phones, TVs), last seen first, searched and counted by the
 * server; they are rows of the Devices list. A phone is online only while the app is open, so 10 s is often enough.
 */
export const appListQuery = (workspace: string, text: string) =>
  queryOptions({
    queryKey: queryKeys.appList(workspace, text),
    queryFn: ({ signal }) => cursorPage<App>("apps", { workspace, ...(text && { q: text }) }, 1, signal),
    placeholderData: keepWithinWorkspace(workspace),
    refetchInterval: 10_000,
    refetchIntervalInBackground: false,
  })
