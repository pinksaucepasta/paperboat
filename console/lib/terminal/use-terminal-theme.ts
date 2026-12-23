"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useHydrated } from "@/lib/use-hydrated"
import { useTheme } from "next-themes"
import { useEffect, useSyncExternalStore } from "react"
import { useApiQuery } from "@/lib/api"
import { guestApi } from "@/lib/terminal/queries"
import { automaticTheme, resolveTerminalTheme } from "@/lib/terminal/themes"
import { preferencesQuery, setPreferences, type Preferences } from "@/lib/transfer-mode"

/** One value of this browser. Used when storage is blocked, `memory` carries it until the page reloads. */
function stored(key: string) {
  const listeners = new Set<() => void>()
  let memory: string | null = null
  const read = () => {
    try {
      return localStorage.getItem(key) ?? memory
    } catch {
      return memory
    }
  }
  return {
    read,
    write(value: string | null) {
      if (value === read()) return
      memory = value
      try {
        if (value === null) localStorage.removeItem(key)
        else localStorage.setItem(key, value)
      } catch {
        // Blocked storage: see `memory`.
      }
      listeners.forEach((listener) => listener())
    },
    subscribe(listener: () => void) {
      listeners.add(listener)
      const onStorage = (event: StorageEvent) => event.key === key && listener()
      window.addEventListener("storage", onStorage)
      return () => {
        listeners.delete(listener)
        window.removeEventListener("storage", onStorage)
      }
    },
  }
}

/** A theme picked in a terminal's theme menu is this browser's own. Without one the account's default applies. */
const own = stored("paperboat:terminal-theme")
/** The account's default as last read, so a terminal opens in it before the answer. */
const lastDefault = stored("paperboat:terminal-theme-default")

const none = () => null

/** The terminal theme here: this browser's choice, else the account's default, else Automatic. */
export function useTerminalTheme() {
  const queryClient = useQueryClient()
  const choice = useSyncExternalStore(own.subscribe, own.read, none)
  const last = useSyncExternalStore(lastDefault.subscribe, lastDefault.read, none)
  // guestApi: a guest with a code has no account, so no default, and must not be sent to sign-in.
  const { data } = useApiQuery({
    ...preferencesQuery,
    queryFn: ({ signal }) => guestApi<Preferences>("me/preferences", { signal }),
  })
  const saved = data?.terminal_theme
  useEffect(() => {
    if (saved) lastDefault.write(saved)
  }, [saved])
  const { resolvedTheme } = useTheme()
  // The server draws the page dark and cannot know better; a light first render in the browser would keep its dark frame.
  const hydrated = useHydrated()
  const appearance: "dark" | "light" = hydrated && resolvedTheme === "light" ? "light" : "dark"
  const account = saved ?? last ?? automaticTheme
  const save = useMutation({
    mutationFn: (id: string) => setPreferences({ terminal_theme: id }),
    onSuccess: (next) => {
      queryClient.setQueryData(preferencesQuery.queryKey, next)
      lastDefault.write(next.terminal_theme)
    },
  })
  return {
    theme: resolveTerminalTheme(choice ?? account, appearance),
    appearance,
    /** This browser's own choice, null without one. */
    choice,
    /** The account's default. */
    account,
    signedIn: Boolean(data),
    /** Picks a theme for this browser; null goes back to the account's default. */
    choose: own.write,
    /** Makes a theme the account's default. */
    save,
  }
}
