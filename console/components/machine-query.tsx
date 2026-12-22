"use client"

import { createContext, useContext, useEffect, useState } from "react"
import { useShellState } from "@/lib/use-shell-state"
import { machineUrl, type MachineUrl } from "@/lib/machine-tab"
import { useOpenedUrl } from "@/components/list-toolbar"

/**
 * The machines page's search text (which also carries `key:value` filters, see
 * `lib/machine-filter.ts`), shared so the stat cards above the table can set filters on it.
 */
const MachineQuery = createContext<[string, (query: string) => void] | null>(null)

const home = machineUrl("")
const UrlContext = createContext<MachineUrl>(home)

/**
 * Starts from `?q=` (a tag link such as /?q=tag:prod), so pages can link to a filtered list; typing
 * takes over until the page is opened again from a link. The URL is read whenever the page is
 * shown: on mount, when Next shows the page it kept (its effects run again then), and on `openedUrl`. The server's
 * per-request render passes the URL it was asked for as `initial`, so a filtered link never paints
 * the unfiltered list first.
 */
export function MachineQueryProvider({ initial, children }: { initial?: MachineUrl; children: React.ReactNode }) {
  const [url, setUrl] = useState<MachineUrl>(initial ?? home)
  const [typed, setTyped] = useShellState<{ text: string; under: MachineUrl } | null>("machine-query.tsx:typed", null)
  // Reads the URL each time the page is shown: Next re-runs effects when it shows the kept page.
  // eslint-disable-next-line react-hooks/set-state-in-effect
  useEffect(() => setUrl(machineUrl(window.location.search)), [])
  useOpenedUrl((search) => setUrl(machineUrl(search)))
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
