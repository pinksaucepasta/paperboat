"use client"

import { useSearchParams } from "next/navigation"
import { useCallback, useEffect, useRef, useState } from "react"
import { replaceParams } from "@/lib/replace-params"

/*
 * Tabs, filters and searches live in the URL, so a reload, Back from a record and a link sent to a colleague
 * all open the same view.
 */

/** One filter (`?key=value`, absent at its default). */
export function useUrlParam(key: string, initial = ""): [string, (value: string) => void] {
  const value = useSearchParams().get(key) ?? initial
  const set = useCallback(
    (next: string) => {
      replaceParams((params) => {
        if (next === initial) params.delete(key)
        else params.set(key, next)
        // Another filter is another list: it starts at its first page.
        params.delete("after")
        params.delete("page")
      })
    },
    [key, initial],
  )
  return [value, set]
}

/** A search kept in the URL: what the field shows, its setter, and the value to ask the server for once typing pauses. */
export function useUrlSearch(key: string): [string, (value: string) => void, string] {
  const [settled, settle] = useUrlParam(key)
  const [typed, setTyped] = useState(settled)
  const [seen, setSeen] = useState(settled)
  const [sent, setSent] = useState(settled)
  // The URL changed: by a link, which the field follows, or by the field itself, whose text may be ahead by now.
  if (settled !== seen) {
    setSeen(settled)
    if (settled !== sent) setTyped(settled)
  }
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const type = (next: string) => {
    setTyped(next)
    clearTimeout(timer.current)
    timer.current = setTimeout(() => {
      setSent(next)
      settle(next)
    }, 300)
  }
  return [typed, type, settled]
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
