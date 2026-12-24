"use client"

import { createContext, useContext, useEffect, useEffectEvent, useSyncExternalStore } from "react"

/**
 * The selected workspace ("personal" or a team slug) lives in a cookie so it survives reloads
 * and new tabs, the way a Tailscale tailnet selection does. The control plane validates the
 * selection on every request; this is only the user's preference.
 */
const cookieName = "pb-workspace"
const personal = "personal"
const listeners = new Set<() => void>()

function read(): string {
  const match = document.cookie.match(/(?:^|;\s*)pb-workspace=([a-z0-9-]{1,63})(?:;|$)/)
  return match?.[1] ?? personal
}

export function setWorkspace(id: string) {
  const secure = location.protocol === "https:" ? "; Secure" : ""
  document.cookie = `${cookieName}=${id}; Path=/; Max-Age=31536000; SameSite=Lax${secure}`
  listeners.forEach((listener) => listener())
}

function subscribe(listener: () => void) {
  listeners.add(listener)
  // Another tab may have switched workspace (the cookie is shared): look again when this one is back.
  window.addEventListener("focus", listener)
  return () => {
    listeners.delete(listener)
    window.removeEventListener("focus", listener)
  }
}

/** The workspace the server rendered for (from the same cookie), so hydration agrees with it. */
export const ServerWorkspace = createContext(personal)

export function useWorkspaceId(): string {
  const server = useContext(ServerWorkspace)
  return useSyncExternalStore(subscribe, read, () => server)
}

/** Calls `onSwitch` when another workspace is selected, here or in another tab; not for the first one shown. */
export function useWorkspaceSwitch(onSwitch: (workspace: string) => void) {
  const switched = useEffectEvent(onSwitch)
  useEffect(() => {
    let shown = read()
    return subscribe(() => {
      const next = read()
      if (next === shown) return
      shown = next
      switched(next)
    })
  }, [])
}

/** Pages about one thing of a workspace, and the list each goes back to. */
const things: [RegExp, string][] = [
  [/^\/machines\/./, "/"],
  [/^\/previews\/./, "/tunnels"],
  [/^\/tunnels\/./, "/tunnels"],
  [/^\/recordings\/./, "/terminals?view=recordings"],
  [/^\/recipes\/(?!new$)./, "/recipes"],
  [/^\/environment\/vaults\/./, "/environment/vaults"],
  [/^\/network\/regions\/./, "/network/regions"],
]

/**
 * Where a page is once another workspace is selected: one thing's page goes to its list, and a list keeps only its tab.
 * The picked machine, page number, search and open item in its address are the old workspace's. A link that names the
 * workspace just selected (`?workspace=`, the phone app's) stays where it points.
 */
export function afterSwitch(url: URL, selected?: string): string {
  if (selected && url.searchParams.get("workspace") === selected) return url.pathname + url.search
  const list = things.find(([thing]) => thing.test(url.pathname))?.[1]
  if (list) return list
  const kept = new URLSearchParams([...url.searchParams].filter(([key]) => key === "tab" || key === "view")).toString()
  return url.pathname + (kept && `?${kept}`)
}
