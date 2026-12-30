"use client"

import { createContext, useContext, useEffect, useSyncExternalStore } from "react"

/*
 * How many rows a list had the last time it loaded, per browser (a count, never data), so its
 * loading state draws that many and the page doesn't shrink or grow when the rows arrive.
 */
const prefix = "pb-rows:"
const subscribeNothing = () => () => {}

/**
 * The counts as an app's own server read them from its cookie, so that its first HTML has them too. The admin panel does this;
 * the console, whose first HTML is made before it knows the visitor, keeps them in the browser (ShellRowCount).
 */
export const CountsFromCookie = createContext<{ counts: Map<string, number>; path: string } | null>(null)

/** Puts one count in the cookie, which holds 4 KB: the oldest ones go. */
function keep(counts: Map<string, number>, key: string, count: number) {
  counts.delete(key)
  counts.set(key, count)
  let kept = [...counts]
  let value = encodeURIComponent(JSON.stringify(kept))
  while (value.length > 3_500) value = encodeURIComponent(JSON.stringify((kept = kept.slice(1))))
  document.cookie = `pb-rows=${value}; path=/; max-age=31536000; samesite=strict`
}

/** What `{path}` in a key stands for in the browser: this page, in the selected workspace. */
const here = () => (/(?:^|; )pb-workspace=([a-z0-9-]+)/.exec(document.cookie)?.[1] ?? "") + window.location.pathname

function read(key: string): number | undefined {
  try {
    const value = localStorage.getItem(prefix + key)
    return value === null ? undefined : Number(value)
  } catch {
    return undefined
  }
}

/** The count stored under `key`, in which `{path}` is the open page (undefined on the server and on a first visit); stores `current` once known. */
export function useLastCount(key: string, current: number | undefined): number | undefined {
  const cookie = useContext(CountsFromCookie)
  const counts = cookie?.counts
  const inCookie = cookie ? key.replace("{path}", cookie.path) : key
  // Without the cookie the server can't know it, so hydration renders without it and the stored count follows.
  const stored = useSyncExternalStore(
    subscribeNothing,
    () => (counts ? counts.get(inCookie) : read(key.replace("{path}", here()))),
    () => counts?.get(inCookie),
  )
  useEffect(() => {
    if (current === undefined) return
    if (counts) return keep(counts, inCookie, current)
    try {
      localStorage.setItem(prefix + key.replace("{path}", here()), String(current))
    } catch {
      // Storage unavailable (private mode): the next load falls back to the default.
    }
  }, [counts, inCookie, key, current])
  return stored
}

/**
 * How many of something this page has: `now` once that is known; until then as many as last time, or `first` on a first visit.
 * A part that is only there sometimes (what needs attention, a panel with nothing in it) counts as 0 or 1.
 */
export function useCount(name: string, now: number | undefined, first = 0): number {
  const last = useLastCount(`{path}:${name}`, now)
  return now ?? last ?? first
}
