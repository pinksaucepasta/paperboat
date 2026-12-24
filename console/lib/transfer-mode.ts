"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, type Schemas } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"

/**
 * File transfer modes (PLAN 3b), turned on as the parts deploy: the account preference
 * (GET/PATCH /v1/me/preferences), then transfer progress on Team Inbox requests.
 */
export const transferModesLive = { preference: true, progress: true } as const

export type TransferMode = "automatic" | "unlimited"

/** The two choices as the console words them, one line each. */
export const transferModes: Record<TransferMode, { label: string; detail: string }> = {
  automatic: {
    label: "Automatic",
    detail: "Files up to 2 GB. Relays are used when machines can’t connect directly.",
  },
  unlimited: {
    label: "Unlimited",
    detail: "Files of any size. Only over a direct connection or your own relays.",
  },
}

/** Why a transfer is paused (pause_reason), in the app's words too (mobile/lib/ui/files/team_rows.dart). */
export function pauseText(reason: string | undefined, to: string): string {
  if (reason === "destination_offline") return `${to} is offline. It continues when it is back.`
  if (reason === "no_eligible_path")
    return "Waiting for a direct connection or your relay. These machines can’t connect directly and you have no relay of your own."
  return "Paused"
}

export type Preferences = Schemas["AccountPreferences"]

/** The account's preferences (GET /v1/me/preferences); the CLI's transfers.mode is the same field. */
export const preferencesQuery = queryOptions({
  queryKey: queryKeys.preferences,
  queryFn: ({ signal }) => api<Preferences>("me/preferences", { signal }),
  enabled: transferModesLive.preference,
})

/** Changes only the given preferences; the answer is all of them. */
export const setPreferences = (change: Partial<Preferences>) =>
  api<Preferences>("me/preferences", {
    method: "PATCH",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(change),
  })

export const setTransferMode = (mode: TransferMode) => setPreferences({ file_transfer_mode: mode })
