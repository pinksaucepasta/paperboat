"use client"

import { hashKey, hydrate, useQueryClient, type DehydratedState, type QueryClient } from "@tanstack/react-query"
import { useCallback, useContext, useEffect, useMemo, useRef, useState } from "react"
import { PartDrawn, partsLeft } from "@/components/part"
import { ServerQueries } from "@/lib/api"
import { ServerWorkspace } from "@/lib/workspace"
import type { Viewer } from "@/lib/format"
import { useHydrated } from "@/lib/use-hydrated"
import { ViewerTime } from "@/lib/use-time-format"
import { cn } from "@/lib/utils"

type LateRead = { key: readonly unknown[]; value: Promise<unknown> }

/** Makes the server's answer the query's fetch under way; without one the browser asks itself, as for any other read. */
export function follow(client: QueryClient, { key, value }: LateRead) {
  const query = client.getQueryCache().build(client, { queryKey: key, queryHash: hashKey(key) })
  if (query.state.data !== undefined || query.state.fetchStatus !== "idle") return
  const answer = new Promise<unknown>((resolve) => {
    const ask = async () => {
      // Back to before this fetch, so that the query's own one (with its retries and pages) starts afresh.
      await query.cancel({ revert: true, silent: true })
      if (query.getObserversCount() > 0) await query.fetch()
    }
    // `Promise.resolve`: a value React already has calls back at once, before the fetch below that `ask` must cancel.
    Promise.resolve(value)
      .then((data) => (data === undefined ? ask() : resolve(data)), ask)
      .catch(() => {})
  })
  query.fetch(undefined, { initialPromise: answer }).catch(() => {})
}

/**
 * Seeds the query cache with what the server fetched for this page, and tells `useApiQuery` it
 * may render that data during hydration (the server rendered the same).
 *
 * The data is written during render, not via `HydrationBoundary`: that defers queries already
 * in the cache to an effect, and on the server the streamed page's loading fallback has already
 * created them (empty), so the server would render skeletons while the browser renders data.
 * `hydrate` only overwrites older data, so a fresher browser result is kept.
 *
 * What the server is still waiting for (`late`) arrives in the same response: its queries are being fetched already, so
 * nobody asks twice. The browser alone knows how the page looked last time, so its HTML stays unseen until all of it is
 * the browser's own.
 */
export function ServerData({
  state,
  late,
  workspace,
  viewer,
  children,
}: {
  state: DehydratedState
  late: LateRead[]
  workspace: string
  /** The viewer's zone and locale; a nested ServerData without one keeps its parent's. */
  viewer?: Viewer
  children: React.ReactNode
}) {
  const queryClient = useQueryClient()
  // A page's own ServerData sits inside the layout's (session): both sets were server-rendered.
  const outer = useContext(ServerQueries)
  const outerViewer = useContext(ViewerTime)
  const hashes = useMemo(() => {
    hydrate(queryClient, state)
    if (typeof window !== "undefined") for (const read of late) follow(queryClient, read)
    return new Set([...outer, ...state.queries.map((query) => query.queryHash)])
  }, [queryClient, state, late, outer])
  const [drawn, setDrawn] = useState(useHydrated())
  const page = useRef<HTMLDivElement>(null)
  // A page this one is in waits for the parts that were in this one's shell.
  const outerDrawn = useContext(PartDrawn)
  const partDrawn = useCallback(() => {
    if (page.current && !partsLeft(page.current)) setDrawn(true)
    outerDrawn()
  }, [outerDrawn])
  useEffect(partDrawn, [partDrawn])
  return (
    <ServerWorkspace value={workspace}>
      <ServerQueries value={hashes}>
        <ViewerTime value={viewer ?? outerViewer}>
          <PartDrawn value={partDrawn}>
            <div
              ref={page}
              data-page-parts
              className={cn("contents", !drawn && (late.length ? "invisible" : "has-data-[slot=skeleton]:invisible"))}
            >
              {children}
            </div>
          </PartDrawn>
        </ViewerTime>
      </ServerQueries>
    </ServerWorkspace>
  )
}
