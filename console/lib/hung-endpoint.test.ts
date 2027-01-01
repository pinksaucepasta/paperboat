import { afterEach, beforeEach, describe, expect, mock, test } from "bun:test"

mock.module("server-only", () => ({}))
mock.module("next/headers", () => ({
  cookies: async () => new Map([["pb-workspace", { value: "personal" }]]),
  headers: async () => new Headers(),
}))
const nextServer = await import("next/server") // mock.module is process-wide: keep every export the other test files use
mock.module("next/server", () => ({ ...nextServer, connection: async () => {} }))
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
const { prefetchSession, readMachinesPage } = await import("@/lib/server/prefetch")
const { api, machinesQuery } = await import("@/lib/api")
const { validatePolicy } = await import("@/lib/policy")
const { cursorPage } = await import("@/lib/cursor-pages")
const { sampleFor } = await import("@/lib/api-sample")

const realFetch = globalThis.fetch
let aborted: string[] = []

/** A server that answers /me at once and never answers anything else until the caller gives up. */
beforeEach(() => {
  aborted = []
  globalThis.fetch = ((input: string | URL, init?: RequestInit) => {
    const url = String(input)
    if (url.endsWith("/v1/me")) return Promise.resolve(Response.json({ data: sampleFor("GET /v1/me", { id: "u1" }) }))
    return new Promise((_, reject) =>
      init?.signal?.addEventListener("abort", () => {
        aborted.push(url)
        reject(init.signal!.reason)
      }),
    )
  }) as typeof fetch
})
afterEach(() => {
  globalThis.fetch = realFetch
})

describe("a hung endpoint", () => {
  test("the page is sent at once with what answered; the rest follows, or is given up within one timeout", async () => {
    const started = Date.now()
    const { state, late } = await prefetchSession(readMachinesPage)
    expect(Date.now() - started).toBeLessThan(1_000)
    expect(JSON.stringify(state)).toContain("u1")
    expect(late.length).toBe(11)
    expect(await Promise.all(late.map((read) => read.value))).toEqual(Array(11).fill(undefined))
    expect(Date.now() - started).toBeLessThan(4_000)
    expect(aborted.length).toBe(10)
    expect(aborted.some((url) => url.includes("/v1/billing/"))).toBe(false)
  })

  test("a cold-start prefetch skips billing until client-configuration lists it", async () => {
    let features: string[] = []
    const requested: string[] = []
    globalThis.fetch = ((input: string | URL) => {
      const url = String(input)
      requested.push(new URL(url).pathname)
      if (url.endsWith("/v1/client-configuration"))
        return Promise.resolve(
          Response.json({ data: { version: "1", machines_url: "https://machines.example.test", features } }),
        )
      if (url.endsWith("/v1/me")) return Promise.resolve(Response.json({ data: sampleFor("GET /v1/me", { id: "u1" }) }))
      if (url.endsWith("/v1/workspaces"))
        return Promise.resolve(Response.json({ data: { items: [{ id: "personal", kind: "personal" }] } }))
      return Promise.resolve(Response.json({ data: {} }))
    }) as typeof fetch
    await prefetchSession(readMachinesPage)
    expect(requested.some((p) => p.startsWith("/v1/billing/"))).toBe(false)

    // Once client-configuration reports billing, subsequent prefetches ask for it.
    features = ["billing"]
    requested.length = 0
    await prefetchSession(readMachinesPage)
    expect(requested.some((p) => p.startsWith("/v1/billing/"))).toBe(false)
    requested.length = 0
    await prefetchSession(readMachinesPage)
    expect(requested.some((p) => p.startsWith("/v1/billing/"))).toBe(true)
  })

  test("a browser read stops when its query is cancelled", async () => {
    const caller = new AbortController()
    const read = api("machines/overview", { signal: caller.signal })
    caller.abort()
    expect(read).rejects.toMatchObject({ name: "AbortError" })
    expect(aborted).toHaveLength(1)
  })

  test("a paged query's every page request stops when the query is cancelled", async () => {
    const caller = new AbortController()
    const run = machinesQuery("personal").queryFn as (context: { signal: AbortSignal }) => Promise<unknown>
    const paged = run({ signal: caller.signal })
    const settled = paged.catch((error: Error) => error.name)
    caller.abort()
    expect(await settled).toBe("AbortError")
    expect(aborted).toHaveLength(1)
  })

  test("a cursor-paged list stops when its query is cancelled", async () => {
    const caller = new AbortController()
    const settled = cursorPage("machines", { workspace: "personal" }, 1, caller.signal).catch((e: Error) => e.name)
    caller.abort()
    expect(await settled).toBe("AbortError")
    expect(aborted).toHaveLength(1)
  })

  test("a POST-style read (policy validation) stops when its query is cancelled", async () => {
    const caller = new AbortController()
    const settled = validatePolicy("personal", "{}", caller.signal).catch((e: Error) => e.name)
    caller.abort()
    expect(await settled).toBe("AbortError")
    expect(aborted).toHaveLength(1)
  })
})
