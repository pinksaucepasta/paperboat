"use client"

import { useQueryClient, type UseQueryOptions } from "@tanstack/react-query"
import { useEffect } from "react"
import { useApiQuery } from "@/lib/api"

type TotalQuery = UseQueryOptions<number, Error, number, readonly unknown[]>

/**
 * How many rows each of a list's two views has. The view on screen already carries its total, so only the other one is
 * asked for; a search hides the total of the view on screen, and only then is that asked for too.
 */
export function useViewTotals(
  queries: [TotalQuery, TotalQuery],
  /** The view on screen, 0 or 1. */
  shown: 0 | 1,
  page: { data?: { total: number }; isPlaceholderData: boolean },
  { searching, enabled = true }: { searching: boolean; enabled?: boolean },
): [number | undefined, number | undefined] {
  const queryClient = useQueryClient()
  const own = !searching && !page.isPlaceholderData ? page.data?.total : undefined
  const first = useApiQuery({ ...queries[0], enabled: enabled && (shown !== 0 || searching) })
  const second = useApiQuery({ ...queries[1], enabled: enabled && (shown !== 1 || searching) })
  // Kept for when the other view is shown, so its toggle never loses its number.
  const key = JSON.stringify(queries[shown].queryKey)
  useEffect(() => {
    if (own !== undefined) queryClient.setQueryData(JSON.parse(key), own)
  }, [own, key, queryClient])
  return shown === 0 ? [own ?? first.data, second.data] : [first.data, own ?? second.data]
}
