"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, type App, type Data } from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import { queryKeys } from "@/lib/query-keys"

/** One signed-in Paperboat app (a phone) as its device page shows it. */
export type AppDevice = Data<"/v1/apps/{app_id}">

/** "Android 16": the app's system, without the version until the app has reported it. */
export const appSystem = (app: App) =>
  [app.platform && formatPlatform(app.platform), app.os_version].filter(Boolean).join(" ")

/** "3 files": what machines hold until the app collects it. */
export const waitingFiles = (app: App) => `${app.waiting_files} ${app.waiting_files === 1 ? "file" : "files"}`

export const appQuery = (id: string) =>
  queryOptions({
    queryKey: queryKeys.app(id),
    queryFn: ({ signal }) => api<AppDevice>(`apps/${encodeURIComponent(id)}`, { signal }),
    refetchInterval: 30_000,
    refetchIntervalInBackground: false,
  })

/** Gives the app a new name (the server trims it and keeps it as typed). */
export function renameApp(id: string, label: string): Promise<AppDevice> {
  return api<AppDevice>(`apps/${encodeURIComponent(id)}`, {
    method: "PATCH",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ label }),
  })
}
