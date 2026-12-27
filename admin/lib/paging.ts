"use client"

import { useQuery, type UseQueryResult } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { allItems } from "@/lib/all-items"
import { api, useApiQuery, type ApiError } from "@/lib/api"

export const pageSize = 50

type Page = { next_cursor?: string }

export type CursorList<T> = UseQueryResult<T, ApiError> & { page: number; hasNext: boolean; go: (page: number) => void }

/**
 * A server-paged list. `filters` (empty values dropped) are query parameters. The cursors of the pages passed on the way
 * are kept in the URL (`?after=`), so a reload, Back and a shared link open the same page and Previous never guesses.
 * shortcut: the URL grows by one cursor a page; a list someone reads hundreds of pages deep needs a jump instead.
 */
export function useCursorList<T extends Page>(
  path: string | null,
  filters: Record<string, string> = {},
  { refetchMs }: { refetchMs?: number | ((data: T | undefined) => number) } = {},
): CursorList<T> {
  const cursors = (useSearchParams().get("after") ?? "").split(",").filter(Boolean)
  const page = cursors.length + 1
  const params = new URLSearchParams(Object.entries(filters).filter(([, value]) => value))
  params.set("limit", String(pageSize))
  if (page > 1) params.set("cursor", cursors[page - 2])
  const query = params.toString()
  const result = useApiQuery<T>(["list", path, query], path && `${path}?${query}`, refetchMs)
  const data = result.data
  const next = data?.next_cursor
  return {
    ...result,
    page,
    hasNext: Boolean(next),
    go: (to) => {
      const url = new URL(window.location.href)
      const kept = to > page && next ? [...cursors, next] : cursors.slice(0, to - 1)
      if (kept.length) url.searchParams.set("after", kept.join(","))
      else url.searchParams.delete("after")
      window.history.pushState(null, "", url)
      window.scrollTo(0, 0)
    },
  }
}

/** Every item of a list shown or chosen from whole (regions, plans): read page by page to the last. */
export function useAllPages<T>(path: string | null, refetchMs?: number | ((items: T[] | undefined) => number)) {
  return useQuery<T[], ApiError>({
    queryKey: ["all", path],
    enabled: path !== null,
    refetchInterval: typeof refetchMs === "function" ? (query) => refetchMs(query.state.data) : refetchMs,
    queryFn: ({ signal }) =>
      allItems<T>((at) => api(`${path}${path!.includes("?") ? "&" : "?"}${new URLSearchParams(at)}`, signal)),
  })
}
