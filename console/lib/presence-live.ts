import type { QueryClient } from "@tanstack/react-query"
import { api, ApiError, type Data } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"
import { presenceShown, readPresence, setPresenceLive } from "@/lib/presence"

const second = 1_000

const pause = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    const timer = setTimeout(resolve, ms)
    signal.addEventListener("abort", () => (clearTimeout(timer), resolve()), { once: true })
  })

/** Holds one request at the server, which answers when a machine the account can see changed, or after 25 s. */
async function follow(client: QueryClient, signal: AbortSignal) {
  // Read with the page, then what the tab last heard, also from before it was hidden: a change since is answered at once.
  let generation = client.getQueryData<string>(queryKeys.presence) ?? ""
  if (generation) setPresenceLive(true)
  // The page's own reads and files go first. Nothing is missed meanwhile: the wait names the generation read with them.
  do await pause(second, signal)
  while (!signal.aborted && (document.readyState !== "complete" || client.isFetching() > 0))
  for (let failures = 0; !signal.aborted; ) {
    const asked = Date.now()
    try {
      const { generation: next } = await api<Data<"/v1/machines/events">>(
        `machines/events${generation && `?${new URLSearchParams({ generation })}`}`,
        { signal },
      )
      if (signal.aborted) return
      failures = 0
      const changed = next !== generation
      generation = next
      client.setQueryData(queryKeys.presence, generation)
      setPresenceLive(true)
      if (!changed) {
        // Sent away early: the server is stopping. Its tabs come to the next one spread out.
        if (Date.now() - asked < 5 * second) await pause(Math.random() * 4 * second, signal)
        continue
      }
      readPresence()
      await pause(3 * second, signal) // many machines changing together (a fleet update) are read together
    } catch (error) {
      if (signal.aborted) return
      setPresenceLive(false) // back to the timers
      // Spread out, so a server that restarts does not get every open tab in the same moment.
      const most = Math.min(60, 4 * 2 ** failures++) * second
      const least = error instanceof ApiError ? (error.retryAfterMs ?? 0) : 0
      await pause(least + Math.random() * most, signal)
    }
  }
}

/** Keeps the wait while the tab is visible and shows a machine's presence. Returns the cleanup. */
export function followPresence(client: QueryClient): () => void {
  let running: AbortController | undefined
  let leaving: ReturnType<typeof setTimeout> | undefined
  const stop = () => {
    running?.abort()
    running = undefined
    setPresenceLive(false)
  }
  const check = () => {
    clearTimeout(leaving)
    if (document.visibilityState !== "visible") return stop()
    if (!presenceShown()) {
      // The next page usually shows machines too.
      if (running) leaving = setTimeout(() => !presenceShown() && stop(), second)
      return
    }
    if (running) return
    running = new AbortController()
    void follow(client, running.signal)
  }
  const unsubscribe = client.getQueryCache().subscribe(({ type }) => {
    if (type === "observerAdded" || type === "observerRemoved" || type === "observerOptionsUpdated") check()
  })
  document.addEventListener("visibilitychange", check)
  check()
  return () => {
    clearTimeout(leaving)
    unsubscribe()
    document.removeEventListener("visibilitychange", check)
    stop()
  }
}
