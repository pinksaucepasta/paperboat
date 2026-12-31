"use client"

import { useQuery, useQueryClient, type UseQueryResult } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { allItems } from "@/lib/all-items"
import { errorToast } from "@/components/error-reference"
import { api, checkOperatorOnRefusal, pollInterval, useApiQuery, type ApiError } from "@/lib/api"

export const pageSize = 50

type Page = { next_cursor?: string }

/** The page an address opens: its number, and the cursor it starts at (none on the first). */
export function pageIn(address: Pick<URLSearchParams, "get">): { page: number; cursor?: string } {
  const cursor = address.get("after")
  if (!cursor) return { page: 1 }
  const page = Number(address.get("page"))
  return { page: Number.isInteger(page) && page > 1 ? page : 2, cursor }
}

/** Where page `page` of a list starts, counted from its first; undefined when the list has become shorter. */
export async function startOfPage(page: number, read: (cursor: string | undefined) => Promise<Page>) {
  let start: string | undefined
  for (let at = 1; at < page; at++) {
    start = (await read(start)).next_cursor
    if (!start) return undefined
  }
  return start
}

const beforeKey = (list: string, cursor: string) => `pb-before:${list}:${cursor}`
function keepBefore(list: string, cursor: string, before: string) {
  try {
    sessionStorage.setItem(beforeKey(list, cursor), before)
  } catch {
    // Storage unavailable or full: the page before is counted from the first.
  }
}
function readBefore(list: string, cursor: string) {
  try {
    return sessionStorage.getItem(beforeKey(list, cursor)) ?? undefined
  } catch {
    return undefined
  }
}

export type CursorList<T> = UseQueryResult<T, ApiError> & { page: number; hasNext: boolean; go: (page: number) => void }

/**
 * A server-paged list. `filters` (empty values dropped) are query parameters. The address has the page's cursor and number
 * (`?after=&page=`), so a reload, Back and a shared link open the same page. A cursor only leads on: where the page before
 * starts this browser remembers, and for a link from someone else it is counted from the first page.
 */
export function useCursorList<T extends Page>(
  path: string | null,
  filters: Record<string, string> = {},
  { refetchMs }: { refetchMs?: number | ((data: T | undefined) => number) } = {},
): CursorList<T> {
  const { page, cursor } = pageIn(useSearchParams())
  const params = new URLSearchParams(Object.entries(filters).filter(([, value]) => value))
  params.set("limit", String(pageSize))
  const list = `${path}?${params}`
  if (cursor) params.set("cursor", cursor)
  const query = params.toString()
  const result = useApiQuery<T>(["list", path, query], path && `${path}?${query}`, refetchMs)
  const data = result.data
  const next = data?.next_cursor
  return {
    ...result,
    page,
    hasNext: Boolean(next),
    go: (to) => {
      const from = window.location.href
      const show = (start: string | undefined) => {
        // Gone elsewhere while the page before was looked for.
        if (window.location.href !== from) return
        const url = new URL(from)
        for (const [name, value] of [
          ["after", start],
          ["page", start && String(to)],
        ] as const)
          if (value) url.searchParams.set(name, value)
          else url.searchParams.delete(name)
        window.history.pushState(null, "", url)
        window.scrollTo(0, 0)
      }
      if (to > page) {
        if (next && cursor) keepBefore(list, next, cursor)
        return show(next)
      }
      const before = to > 1 && cursor ? readBefore(list, cursor) : undefined
      if (to === 1 || before) return show(before)
      startOfPage(to, (start) => api<Page>(start ? `${list}&cursor=${encodeURIComponent(start)}` : list)).then(
        show,
        (error) => errorToast("Couldn’t open the page before", error),
      )
    },
  }
}

/** Every item of a list shown or chosen from whole (regions, plans): read page by page to the last. */
export function useAllPages<T>(path: string | null, refetchMs?: number | ((items: T[] | undefined) => number)) {
  const client = useQueryClient()
  return useQuery<T[], ApiError>({
    queryKey: ["all", path],
    enabled: path !== null,
    refetchInterval: pollInterval(refetchMs),
    queryFn: async ({ signal }) => {
      try {
        return await allItems<T>((at) =>
          api(`${path}${path!.includes("?") ? "&" : "?"}${new URLSearchParams(at)}`, signal),
        )
      } catch (error) {
        checkOperatorOnRefusal(client, path, error)
        throw error
      }
    },
  })
}
