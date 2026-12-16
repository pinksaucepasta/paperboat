"use client"

import { createContext, useContext, useEffect, useState } from "react"
import { useShellState } from "@/lib/use-shell-state"
import { parseMachineTab, type MachineTab } from "@/lib/machine-tab"

/**
 * The machines page's search text (which also carries `key:value` filters, see
 * `lib/machine-filter.ts`), shared so the stat cards above the table can set filters on it.
 */
const MachineQuery = createContext<[string, (query: string) => void] | null>(null)

/** The page's URL as it was when the page was last shown: `?q=`, `?page=` and `?tab=` (recipes, apps). */
export type { MachineTab }
export type MachineUrl = { q: string; page: number; tab: MachineTab }
const UrlContext = createContext<MachineUrl>({ q: "", page: 1, tab: "direct" })

const readUrl = (): MachineUrl => {
  const params = new URLSearchParams(window.location.search)
  return { q: params.get("q") ?? "", page: Number(params.get("page")) || 1, tab: parseMachineTab(params.get("tab")) }
}

/**
 * Starts from `?q=` (a tag link such as /?q=tag:prod), so pages can link to a filtered list; typing
 * takes over until the page is opened again from a link. The URL is read whenever the page is
 * shown: on mount, and when Next shows the page it kept (its effects run again then). The server's
 * per-request render passes the URL it was asked for as `initial`, so a filtered link never paints
 * the unfiltered list first.
 */
export function MachineQueryProvider({ initial, children }: { initial?: MachineUrl; children: React.ReactNode }) {
  const [url, setUrl] = useState<MachineUrl>(initial ?? { q: "", page: 1, tab: "direct" })
  const [typed, setTyped] = useShellState<{ text: string; under: MachineUrl } | null>("machine-query.tsx:typed", null)
  // Reads the URL each time the page is shown: Next re-runs effects when it shows the kept page.
  // eslint-disable-next-line react-hooks/set-state-in-effect
  useEffect(() => setUrl(readUrl()), [])
  const query = typed && typed.under.q === url.q && typed.under.page === url.page ? typed.text : url.q
  const state: [string, (query: string) => void] = [query, (text) => setTyped({ text, under: url })]
  return (
    <MachineQuery value={state}>
      <UrlContext value={url}>{children}</UrlContext>
    </MachineQuery>
  )
}

export function useMachineQuery(): [string, (query: string) => void] {
  const state = useContext(MachineQuery)
  if (!state) throw new Error("useMachineQuery needs MachineQueryProvider")
  return state
}

/** The URL the page was opened with (changes each time the page is shown). */
export const useMachineUrl = () => useContext(UrlContext)
