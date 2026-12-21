"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, type Data } from "@/lib/api"

/** One signed-in Paperboat app (a phone) as its device page shows it. */
export type AppDevice = Data<"/v1/apps/{app_id}">

export const appQuery = (id: string) =>
  queryOptions({
    queryKey: ["machines", "app", id] as const,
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
