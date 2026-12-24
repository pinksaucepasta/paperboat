"use client"

import { useQuery, type UseQueryResult } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { api, useApiQuery, type ApiError } from "@/lib/api"

export const pageSize = 50

type Page = {
  total?: number
  total_capped?: boolean
  next_after?: string
  next_cursor?: string
  next?: string
  pagination?: { total: number; next_offset: number | null; next_cursor?: string }
}

export type CursorList<T> = UseQueryResult<T, ApiError> & { page: number; hasNext: boolean; go: (page: number) => void }

/**
 * A server-paged list. `filters` (empty values dropped) are query parameters. The cursors of the pages passed on the way
 * are kept in the URL (`?after=`), so a reload, Back and a shared link open the same page and Previous never guesses.
 * shortcut: the URL grows by one cursor a page; a list someone reads hundreds of pages deep needs a jump instead.
 */
export function useCursorList<T extends Page>(
  path: string | null,
  filters: Record<string, string> = {},
  {
    cursor = "after",
    refetchMs,
  }: { cursor?: "after" | "cursor"; refetchMs?: number | ((data: T | undefined) => number) } = {},
): CursorList<T> {
  const cursors = (useSearchParams().get("after") ?? "").split(",").filter(Boolean)
  const page = cursors.length + 1
  const params = new URLSearchParams(Object.entries(filters).filter(([, value]) => value))
  params.set("limit", String(pageSize))
  if (page > 1) params.set(cursor, cursors[page - 2])
  const query = params.toString()
  const result = useApiQuery<T>(["list", path, query], path && `${path}?${query}`, refetchMs)
  const data = result.data
  const next = data?.next_after ?? data?.next_cursor ?? data?.next ?? data?.pagination?.next_cursor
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

type AnyPage = { next_after?: string; next?: string } & Record<string, unknown>

/**
 * Every item of a small list we write ourselves (regions, plans): follows the cursors page by page.
 * shortcut: stops after 1000 items; a list that grows past that needs a search on the server.
 */
export function useAllPages<T>(
  path: string | null,
  key: string,
  refetchMs?: number | ((items: T[] | undefined) => number),
) {
  return useQuery<T[], ApiError>({
    queryKey: ["all", path],
    enabled: path !== null,
    refetchInterval: typeof refetchMs === "function" ? (query) => refetchMs(query.state.data) : refetchMs,
    queryFn: async ({ signal }) => {
      const items: T[] = []
      let after = ""
      do {
        const page: AnyPage = await api(
          `${path}${path!.includes("?") ? "&" : "?"}limit=100${after && `&after=${encodeURIComponent(after)}`}`,
          signal,
        )
        items.push(...(page[key] as T[]))
        after = page.next_after ?? page.next ?? ""
      } while (after && items.length < 1000)
      return items
    },
  })
}
