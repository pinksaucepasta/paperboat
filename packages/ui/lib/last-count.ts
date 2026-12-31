"use client"

import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useReducer,
  useSyncExternalStore,
} from "react"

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
export const CountsFromCookie = createContext<{ counts: Map<string, Count>; path: string } | null>(null)

/** One count, or the counts of a list's rows with a dot between them ("41.59"). */
export type Count = number | string

/** Puts one count in the cookie, which holds 4 KB: the oldest ones go. */
function keep(counts: Map<string, Count>, key: string, count: Count) {
  counts.delete(key)
  counts.set(key, count)
  let kept = [...counts]
  let value = encodeURIComponent(JSON.stringify(kept))
  while (value.length > 3_500) value = encodeURIComponent(JSON.stringify((kept = kept.slice(1))))
  document.cookie = `pb-rows=${value}; path=/; max-age=31536000; samesite=strict`
}

/**
 * Fills in what a key leaves to the browser: `{path}` is the page with what picks its list, then `{workspace}`, `{machine}`,
 * `{q}` and `{page}`. Its source is also put in the static shell's inline scripts (shell-scripts.tsx), as next-themes does,
 * so it uses nothing from outside itself.
 */
export function fillKey(key: string): string {
  const params = new URLSearchParams(location.search)
  const workspace = (/(?:^|; )pb-workspace=([a-z0-9-]+)/.exec(document.cookie) || ["", "personal"])[1]
  const values: { [name: string]: string } = {
    workspace,
    path:
      workspace +
      location.pathname +
      ["machine", "tab", "view", "state", "status", "q"].map((name) => params.get(name) || "").join("&"),
    machine: params.get("machine") || (/^\/machines\/([^/]+)/.exec(location.pathname) || ["", ""])[1],
    q: params.get("q") || "",
    page: params.get("page") || "1",
  }
  return key.replace(/\{(\w+)\}/g, (_, name: string) => values[name])
}

function read(key: string): string | undefined {
  try {
    return localStorage.getItem(prefix + fillKey(key)) ?? undefined
  } catch {
    return undefined
  }
}

function store(key: string, count: Count) {
  try {
    localStorage.setItem(prefix + fillKey(key), String(count))
  } catch {
    // Storage unavailable (private mode): the next load falls back to the default.
  }
}

/** Keeps a count that is only known once something is drawn (its width or height), where `useLastCount` finds it. */
export function useKeepCount() {
  const cookie = useContext(CountsFromCookie)
  return useCallback(
    (key: string, count: Count) => {
      if (cookie) keep(cookie.counts, key.replace("{path}", cookie.path), count)
      else store(key, count)
    },
    [cookie],
  )
}

/** What is stored under `key`, in which `{path}` is the open page (undefined on the server and on a first visit); stores `current` once known. */
function useStored(key: string, current: Count | undefined): string | undefined {
  const cookie = useContext(CountsFromCookie)
  const counts = cookie?.counts
  const inCookie = cookie ? key.replace("{path}", cookie.path) : key
  // Without the cookie the server can't know it, so hydration renders without it and the stored count follows.
  const stored = useSyncExternalStore(
    subscribeNothing,
    () => (counts ? counts.get(inCookie)?.toString() : read(key)),
    () => counts?.get(inCookie)?.toString(),
  )
  // A page opened by a click is drawn a moment before the address is its own: look again before it is painted.
  const [, again] = useReducer((times: number) => times + 1, 0)
  useLayoutEffect(() => {
    if (!counts && read(key) !== stored) again()
  }, [counts, key, stored])
  useEffect(() => {
    if (current === undefined) return
    if (counts) keep(counts, inCookie, current)
    else store(key, current)
  }, [counts, inCookie, key, current])
  return stored
}

/** The count stored under `key` (see `useStored`); stores `current` once known. */
export function useLastCount(key: string, current: number | undefined): number | undefined {
  const stored = useStored(key, current)
  return stored === undefined ? undefined : Number(stored)
}

/** The same for a count of each row of a list. */
export function useLastCounts(key: string, current: number[] | undefined): number[] | undefined {
  return useStored(key, current?.join("."))?.split(".").map(Number)
}

/**
 * How many of something this page has: `now` once that is known; until then as many as last time, or `first` on a first visit.
 * A part that is only there sometimes (what needs attention, a panel with nothing in it) counts as 0 or 1.
 */
export function useCount(name: string, now: number | undefined, first = 0): number {
  const last = useLastCount(`{path}:${name}`, now)
  return now ?? last ?? first
}
