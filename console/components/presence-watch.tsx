"use client"

import { useQueryClient } from "@tanstack/react-query"
import { usePathname } from "next/navigation"
import { useEffect } from "react"
import { presenceMatters, watchPresence } from "@/lib/presence"

/** Tells presence (lib/presence.ts) when a page opens and when the tab is back. Renders nothing. */
export function PresenceWatch() {
  const client = useQueryClient()
  const pathname = usePathname()
  useEffect(() => watchPresence(client), [client])
  useEffect(presenceMatters, [pathname])
  return null
}
