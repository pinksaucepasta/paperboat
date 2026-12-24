"use client"

import { QueryObserver, useQueryClient, type QueryClient } from "@tanstack/react-query"
import {
  createContext,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
  type SetStateAction,
} from "react"

/*
 * On a client navigation Next shows the page's static shell (WithSession's Suspense fallback) while
 * the server renders. React never reconciles a fallback with the content that replaces it, so the
 * page remounts and every `useState` the user changed meanwhile is lost. This keeps what the user
 * entered in the shell and hands it to the first render of the server page. Filters and tabs live in
 * the URL instead (useUrlFilter); this is for drafts, dialogs and selections.
 */

/** Keys the user changed in this shell; null outside one. */
const InShell = createContext<Set<string> | null>(null)
const held = new Map<string, unknown>()
/** What a shell held, during the commit that replaces it: the page may have rendered before the last change. */
const leaving = new Map<string, unknown>()

/** The mounted copy of each state, for a shell's copy that is set after the page replaced it (a dialog closed by its save). */
const live = new Map<string, (next: never) => void>()

type Caret = { selector: string; start: number | null; end: number | null; el: HTMLElement }
/** The text field the user last focused in a shell, with its caret: the swap removes that element and focus with it. */
let caret: Caret | null = null

function noteCaret() {
  const el = document.activeElement
  if (!(el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement)) {
    caret = null // focus moved off the fields (a link, a button): nothing to restore
    return
  }
  const label = el.getAttribute("aria-label")
  // Fields are found again by a stable id, name, placeholder or aria-label (React's generated ids differ per copy).
  const selector =
    el.id && !/^base-ui-|_r_/.test(el.id)
      ? `#${CSS.escape(el.id)}`
      : el.name
        ? `[name="${CSS.escape(el.name)}"]`
        : el.placeholder
          ? `[placeholder="${CSS.escape(el.placeholder)}"]`
          : label
            ? `[aria-label="${CSS.escape(label)}"]`
            : null
  caret = selector ? { selector, start: el.selectionStart, end: el.selectionEnd, el } : null
}

/** After the swap commits, puts the caret back in the new copy of the field the user was typing in. */
function restoreCaret() {
  const was = caret
  caret = null
  if (!was) return
  // The page's field may appear a frame or two after the swap (an inner Suspense), so look for it for a short while.
  let frames = 10
  const look = () => {
    // Only when the shell's field is gone and the user has not moved focus elsewhere.
    if (was.el.isConnected || (document.activeElement && document.activeElement !== document.body)) return
    // Next keeps visited pages mounted but hidden: take the visible copy.
    const el = [...document.querySelectorAll<HTMLInputElement | HTMLTextAreaElement>(was.selector)].find((field) =>
      field.checkVisibility(),
    )
    if (!el) {
      if (--frames > 0) requestAnimationFrame(look)
      return
    }
    el.focus({ preventScroll: true })
    if (was.start !== null && was.end !== null) el.setSelectionRange(was.start, was.end)
  }
  requestAnimationFrame(look)
}

/** What the shell is still reading goes on for the page that replaces it, instead of being given up and asked again. */
function keepReads(client: QueryClient) {
  for (const { options, queryKey } of client.getQueryCache().findAll({ type: "active", fetchStatus: "fetching" }))
    setTimeout(
      new QueryObserver(client, { ...options, queryKey, enabled: false }).subscribe(() => {}),
      1_000,
    )
}

/** Wraps the static shell: once the server page has replaced it, what it held is dropped. */
export function ShellScope({ children }: { children: React.ReactNode }) {
  const [keys] = useState(() => new Set<string>())
  const client = useQueryClient()
  // Layout-effect cleanup runs in the commit that swaps the shell for the page, before the page's own layout effects.
  useLayoutEffect(() => {
    const events = ["focusin", "input", "keyup", "pointerup"] as const
    events.forEach((name) => document.addEventListener(name, noteCaret))
    return () => {
      events.forEach((name) => document.removeEventListener(name, noteCaret))
      for (const key of keys) {
        leaving.set(key, held.get(key))
        held.delete(key)
      }
      keys.clear()
      queueMicrotask(() => leaving.clear())
      restoreCaret()
      keepReads(client)
    }
  }, [keys, client])
  return <InShell value={keys}>{children}</InShell>
}

const never = () => () => {}

/**
 * True only while the static shell's HTML is made, never in the browser: that HTML can carry an inline script that fits
 * it to what only the browser knows (the URL, a remembered row count) before it is painted.
 */
export function useShellHtml(): boolean {
  const html = useSyncExternalStore(
    never,
    () => false,
    () => true,
  )
  return useContext(InShell) !== null && html
}

/**
 * `useState` whose value survives the shell → server page swap. `key` names the state uniquely
 * (include any row id). Only a value the user set is carried over, never the initial one.
 */
export function useShellState<T>(key: string): [T | undefined, (next: SetStateAction<T | undefined>) => void]
export function useShellState<T>(key: string, initial: T | (() => T)): [T, (next: SetStateAction<T>) => void]
export function useShellState<T>(key: string, initial?: T | (() => T)): [T, (next: SetStateAction<T>) => void] {
  const shell = useContext(InShell)
  // A shell inside a shell (the machine layout's, then the page's) adopts too, and holds the value on for the next swap.
  const adopt = held.has(key)
  const [value, setValue] = useState<T>(() =>
    adopt ? (held.get(key) as T) : typeof initial === "function" ? (initial as () => T)() : (initial as T),
  )
  const touched = useRef(adopt)
  // React can render the page a moment before it swaps the shell out; what was entered in between is taken here.
  useLayoutEffect(() => {
    if (!leaving.has(key)) return
    touched.current = true
    // eslint-disable-next-line react-hooks/set-state-in-effect -- runs once, in the commit of the swap
    setValue(leaving.get(key) as T)
  }, [key])
  useLayoutEffect(() => {
    if (shell && touched.current) {
      held.set(key, value)
      shell.add(key)
    }
  }, [shell, key, value])
  const replaced = useRef(false)
  const set = useCallback(
    (next: SetStateAction<T>) => {
      if (replaced.current) {
        live.get(key)?.(next as never)
        return
      }
      touched.current = true
      setValue(next)
    },
    [key],
  )
  useLayoutEffect(() => {
    replaced.current = false
    live.set(key, set)
    return () => {
      replaced.current = shell !== null
      if (live.get(key) === set) live.delete(key)
    }
  }, [shell, key, set])
  return [value, set]
}
