"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, ApiError } from "@/lib/api"
import type { components } from "@/lib/api-schema"

// A team's or a person's own S3-compatible bucket (contract: shared/teambucket). The server stores the access key encrypted and
// never returns it; the team chooses what the bucket is for. Only ciphertext ever lands in it.

export type TeamBucket = components["schemas"]["TeamBucket"]
export type TeamBucketInput = components["schemas"]["TeamBucketInput"]

/** Without `team`, the signed-in person's own bucket (on a server that has that: personal_bucket). */
const path = (team?: string) => (team ? `teams/${encodeURIComponent(team)}/bucket` : "me/bucket")

/** No bucket answers 404 bucket_not_configured (a team) or no_bucket (your own): that is `null` here, not an error. */
export const bucketQuery = (team?: string) =>
  queryOptions({
    queryKey: team ? ["team", team, "bucket"] : ["me", "bucket"],
    queryFn: async ({ signal }) => {
      try {
        return await api<TeamBucket>(path(team), { signal })
      } catch (error) {
        if (error instanceof ApiError && (error.code === "bucket_not_configured" || error.code === "no_bucket"))
          return null
        throw error
      }
    },
    staleTime: 15_000,
  })

export const saveBucket = (team: string | undefined, input: TeamBucketInput) =>
  api<TeamBucket>(path(team), {
    method: "PUT",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(input),
  })

export const removeBucket = (team?: string) => api<unknown>(path(team), { method: "DELETE" })

/** Server refusals worded for what the person can do next; a refused check carries the bucket's own words. */
export const bucketMessage = (error: unknown) =>
  error instanceof ApiError && error.code === "team_plan_required"
    ? "The team bucket is part of the Teams plan."
    : error instanceof Error
      ? error.message
      : "The team bucket is unavailable. Try again."
