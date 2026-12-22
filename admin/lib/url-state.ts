"use client"

import { useSearchParams } from "next/navigation"
import { useCallback } from "react"

/*
 * Tabs, filters and searches live in the URL, so a reload, Back from a record and a link sent to a colleague
 * all open the same view.
 */

/** One filter (`?key=value`, absent at its default). */
export function useUrlParam(key: string, initial = ""): [string, (value: string) => void] {
  const value = useSearchParams().get(key) ?? initial
  const set = useCallback(
    (next: string) => {
      const url = new URL(window.location.href)
      if (next === initial) url.searchParams.delete(key)
      else url.searchParams.set(key, next)
      window.history.replaceState(null, "", url)
    },
    [key, initial],
  )
  return [value, set]
}

/** A page's tab (`?tab=`); another tab starts without the previous one's filters. */
export function useTab<T extends string>(options: readonly T[]): [T, (value: T) => void] {
  const asked = useSearchParams().get("tab") as T
  const value = options.includes(asked) ? asked : options[0]
  const first = options[0]
  const set = useCallback(
    (next: T) => {
      const url = new URL(window.location.href)
      url.search = next === first ? "" : `tab=${next}`
      window.history.replaceState(null, "", url)
    },
    [first],
  )
  return [value, set]
}
