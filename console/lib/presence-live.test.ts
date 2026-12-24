import { afterAll, afterEach, beforeEach, expect, jest, test } from "bun:test"

import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { sampleFor } from "@/lib/api-sample"
import { machineQuery } from "@/lib/api"
import { watchPresence } from "@/lib/presence"
import { followPresence } from "@/lib/presence-live"
import { queryKeys } from "@/lib/query-keys"

let visible = "visible"
const page = new EventTarget() as Document
Object.defineProperties(page, { visibilityState: { get: () => visible }, readyState: { value: "complete" } })
const real = { window: globalThis.window, document: globalThis.document, fetch: globalThis.fetch }
Object.assign(globalThis, {
  window: Object.assign(new EventTarget(), { location: { pathname: "/", search: "" } }),
  document: page,
})
afterAll(() => void Object.assign(globalThis, real))
const random = Math.random

let generation = 1
let reads = 0
let waits: { known: string | null; ended: boolean }[] = []
let working = true
let stopping = false
let answer: () => void = () => {}
let cleanups: (() => void)[] = []

/** Something about a machine changes on the server. */
function change() {
  generation++
  answer()
}

beforeEach(() => {
  jest.useFakeTimers()
  Math.random = () => 0.5 // the waits are spread at random: a draw near either end moved a read into the next minute
  visible = "visible"
  working = true
  reads = 0
  waits = []
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const url = new URL(input, "http://console.test")
    if (!url.pathname.endsWith("/machines/events")) {
      reads++
      return Response.json({ data: sampleFor("GET /v1/machines/{machine_id}", { id: "m1", online: true }) })
    }
    const wait = { known: url.searchParams.get("generation"), ended: false }
    waits.push(wait)
    if (!working) return Response.json({ error: { code: "unavailable" } }, { status: 503 })
    if (wait.known === String(generation) && !stopping)
      await new Promise<void>((resolve, reject) => {
        const timer = setTimeout(resolve, 25_000)
        answer = () => (clearTimeout(timer), resolve())
        init?.signal?.addEventListener("abort", () => {
          clearTimeout(timer)
          wait.ended = true
          reject(new DOMException("left", "AbortError"))
        })
      })
    return Response.json({ data: { generation: String(generation) } })
  }) as unknown as typeof fetch
  const client = new QueryClient()
  client.setQueryData(
    machineQuery("m1").queryKey,
    sampleFor("GET /v1/machines/{machine_id}", { id: "m1", online: true }) as never,
  )
  cleanups = [
    watchPresence(client),
    followPresence(client),
    new QueryObserver(client, { ...machineQuery("m1"), staleTime: 10_000 }).subscribe(() => {}),
  ]
})
afterEach(() => {
  for (const end of cleanups.reverse()) end()
  jest.useRealTimers()
  Math.random = random
})

async function advance(seconds: number) {
  const before = { reads, waits: waits.length }
  for (let t = 0; t < seconds * 10; t++) {
    jest.advanceTimersByTime(100)
    for (let i = 0; i < 30; i++) await Promise.resolve()
  }
  return { reads: reads - before.reads, waits: waits.length - before.waits }
}

test("a change is read at once, and an idle tab asks 3 or 4 times a minute", async () => {
  await advance(5)
  change()
  expect((await advance(0.5)).reads).toBe(1)
  // More changes right after it are read together, at most every 3 s.
  const before = reads
  for (let i = 0; i < 12; i++) {
    change()
    await advance(1)
  }
  expect(reads - before).toBeLessThanOrEqual(4)
  expect(reads - before).toBeGreaterThanOrEqual(3)
  await advance(60)
  const idle = await advance(60)
  expect(idle.reads).toBe(1)
  expect(idle.waits).toBeLessThanOrEqual(3)
})

test("a hidden tab waits for nothing; what it missed is read when it is shown", async () => {
  await advance(5)
  visible = "hidden"
  page.dispatchEvent(new Event("visibilitychange"))
  expect(waits.at(-1)?.ended).toBe(true)
  change()
  expect((await advance(20)).waits).toBe(0)
  const known = String(generation - 1)
  visible = "visible"
  page.dispatchEvent(new Event("visibilitychange"))
  expect((await advance(2)).reads).toBeGreaterThanOrEqual(1)
  expect(waits.some((wait) => wait.known === known)).toBe(true)
})

test("a page that shows a preference and no machine follows it too, and a guest's page follows nothing", async () => {
  for (const end of cleanups.reverse()) end()
  const page = (queryFn: () => Promise<unknown>) => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    cleanups = [
      followPresence(client),
      new QueryObserver(client, { queryKey: queryKeys.preferences, queryFn }).subscribe(() => {}),
    ]
  }
  let themes = 0
  page(async () => ++themes)
  await advance(5)
  const before = themes
  change()
  await advance(0.5)
  expect(themes).toBe(before + 1)
  for (const end of cleanups.reverse()) end()
  page(() => Promise.reject(new Error("no account")))
  expect((await advance(20)).waits).toBe(0)
})

test("a server that is stopping is not asked in a loop", async () => {
  await advance(5)
  stopping = true
  answer()
  expect((await advance(20)).waits).toBeLessThanOrEqual(30)
  stopping = false
})

test("without the server's word the timers take over, and it is asked again ever more seldom", async () => {
  await advance(5)
  working = false
  change()
  await advance(300)
  const later = await advance(60)
  expect(later.reads).toBe(6)
  expect(later.waits).toBeLessThanOrEqual(8)
  working = true
  await advance(61)
  expect((await advance(60)).reads).toBe(1)
})
