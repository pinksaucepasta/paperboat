import type { QueryClient } from "@tanstack/react-query"
import { api, ApiError, type Data } from "@/lib/api"
import { subscribeVaultLock, vaultUnlocked } from "@/lib/envvault/crypto"
import { queryKeys } from "@/lib/query-keys"
import { presenceShown, readPresence, setPresenceLive } from "@/lib/presence"

const second = 1_000

const pause = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    const timer = setTimeout(resolve, ms)
    signal.addEventListener("abort", () => (clearTimeout(timer), resolve()), { once: true })
  })

/**
 * Until the page's own reads and files are done for a moment, at most 10 s. A request held from the start would compete
 * with them, and a page that is never quiet keeps every browser check that waits for "networkidle". Nothing is missed
 * meanwhile: the wait then names the generation read with the page.
 */
export async function quiet(client: QueryClient, signal: AbortSignal) {
  for (let tries = 0; tries < 20 && !signal.aborted; tries++) {
    await pause(second / 2, signal)
    const last = Math.max(
      0,
      ...performance.getEntriesByType("resource").map((file) => (file as PerformanceResourceTiming).responseEnd),
    )
    if (document.readyState === "complete" && !client.isFetching() && performance.now() - last > second) return
  }
}

/** Holds one request at the server, which answers when a machine or preference of the account changed, or after 25 s. */
async function follow(client: QueryClient, signal: AbortSignal) {
  // Read with the page, then what the tab last heard, also from before it was hidden: a change since is answered at once.
  let generation = client.getQueryData<string>(queryKeys.presence) ?? ""
  if (generation) setPresenceLive(true)
  await quiet(client, signal)
  for (let failures = 0; !signal.aborted;) {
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
      void client.invalidateQueries({ queryKey: queryKeys.preferences })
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

/** Keeps the wait while the tab is visible and shows a machine's presence or a preference, or could give a new machine its ENV. Returns the cleanup. */
export function followPresence(client: QueryClient): () => void {
  let running: AbortController | undefined
  let leaving: ReturnType<typeof setTimeout> | undefined
  const stop = () => {
    running?.abort()
    running = undefined
    setPresenceLive(false)
  }
  // Read, not only asked for: a guest has no account to follow.
  const preferencesShown = () =>
    client
      .getQueryCache()
      .findAll({ queryKey: queryKeys.preferences, type: "active" })
      .some(({ state }) => state.data)
  const shown = () => presenceShown() || preferencesShown() || vaultUnlocked()
  const check = () => {
    clearTimeout(leaving)
    if (document.visibilityState !== "visible") return stop()
    if (!shown()) {
      // The next page usually shows machines too.
      if (running) leaving = setTimeout(() => !shown() && stop(), second)
      return
    }
    if (running) return
    running = new AbortController()
    void follow(client, running.signal)
  }
  const unsubscribe = client.getQueryCache().subscribe(({ type }) => {
    if (
      (type === "updated" && !running) ||
      type === "observerAdded" ||
      type === "observerRemoved" ||
      type === "observerOptionsUpdated"
    )
      check()
  })
  const unsubscribeLock = subscribeVaultLock(check)
  document.addEventListener("visibilitychange", check)
  check()
  return () => {
    clearTimeout(leaving)
    unsubscribe()
    unsubscribeLock()
    document.removeEventListener("visibilitychange", check)
    stop()
  }
}
