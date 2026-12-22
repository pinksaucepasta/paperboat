import { afterEach, expect, test } from "bun:test"
import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { searchHref, searchQuery } from "@/lib/search"

const realFetch = globalThis.fetch
afterEach(() => void (globalThis.fetch = realFetch))

const answer = () => Response.json({ data: { groups: [], failed: [] } })
const settled = async (done: () => boolean) => {
  for (let i = 0; i < 300 && !done(); i++) await Bun.sleep(10)
  expect(done()).toBe(true)
}

test("typing on drops the search before it", async () => {
  const signals: AbortSignal[] = []
  globalThis.fetch = ((_: string, init: RequestInit) => {
    signals.push(init.signal!)
    return signals.length > 1
      ? Promise.resolve(answer())
      : new Promise((_, reject) => init.signal!.addEventListener("abort", () => reject(init.signal!.reason)))
  }) as unknown as typeof fetch
  const client = new QueryClient()
  const observer = new QueryObserver(client, searchQuery("personal", "we"))
  const stop = observer.subscribe(() => {})
  await settled(() => signals.length === 1)
  observer.setOptions(searchQuery("personal", "web"))
  await settled(() => observer.getCurrentResult().isSuccess && !observer.getCurrentResult().isPlaceholderData)
  expect(signals.map((signal) => signal.aborted)).toEqual([true, false])
  stop()
  client.clear()
})

test("too many searches: waits as told and asks again without an error", async () => {
  let calls = 0
  globalThis.fetch = (async () =>
    ++calls === 1
      ? Response.json(
          { error: { code: "rate_limited", message: "x" } },
          { status: 429, headers: { "retry-after": "1" } },
        )
      : answer()) as unknown as typeof fetch
  const client = new QueryClient()
  const observer = new QueryObserver(client, searchQuery("personal", "web"))
  const errors: boolean[] = []
  const stop = observer.subscribe((result) => errors.push(result.isError))
  await settled(() => observer.getCurrentResult().isSuccess)
  expect(calls).toBe(2)
  expect(errors).not.toContain(true)
  stop()
  client.clear()
})

test("a service opens on the Machines page's Services tab, narrowed to it", () => {
  expect(searchHref("port_name", { id: "svc1", name: "nas box" })).toBe("/?tab=services&q=nas%20box&service=svc1")
})
