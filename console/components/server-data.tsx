"use client"

import { hashKey, hydrate, useQueryClient, type DehydratedState, type QueryClient } from "@tanstack/react-query"
import { useContext, useEffect, useMemo, useState } from "react"
import { ServerQueries } from "@/lib/api"
import { ServerWorkspace } from "@/lib/workspace"
import type { Viewer } from "@/lib/format"
import { ViewerTime } from "@/lib/use-time-format"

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
 * nobody asks twice. The browser alone knows how the page looked last time, so its HTML stays unseen until it has.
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
  const [drawn, setDrawn] = useState(late.length === 0)
  // eslint-disable-next-line react-hooks/set-state-in-effect -- the first moment the browser has drawn the page itself
  useEffect(() => setDrawn(true), [])
  return (
    <ServerWorkspace value={workspace}>
      <ServerQueries value={hashes}>
        <ViewerTime value={viewer ?? outerViewer}>
          <div className={drawn ? "contents" : "invisible contents"}>{children}</div>
        </ViewerTime>
      </ServerQueries>
    </ServerWorkspace>
  )
}
