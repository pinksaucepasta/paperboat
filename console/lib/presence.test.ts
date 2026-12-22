import { afterAll, beforeEach, expect, jest, test } from "bun:test"

import { focusManager, QueryClient, QueryObserver } from "@tanstack/react-query"
import { awaitPresence, machinePresence, presence, presenceMatters, presenceRead, watchPresence } from "@/lib/presence"

const page = new EventTarget() as Document
Object.defineProperty(page, "visibilityState", { value: "visible" })
const real = { window: globalThis.window, document: globalThis.document }
Object.assign(globalThis, { window: new EventTarget(), document: page })
jest.useFakeTimers()
afterAll(() => {
  jest.useRealTimers()
  Object.assign(globalThis, real)
})

let reads = 0
let machine = { id: "m1", online: true, update: null as { state: string } | null }
let client: QueryClient
let stop: () => void
const watching: (() => void)[] = []

function watch(queryKey: readonly unknown[], refetchInterval: typeof presence.refetchInterval, list: boolean) {
  const observer = new QueryObserver(client, {
    ...presence,
    refetchInterval,
    queryKey,
    queryFn: async () => {
      reads++
      return presenceRead<unknown>(client, queryKey, list ? { items: [machine] } : machine)
    },
    staleTime: 10_000,
  })
  watching.push(observer.subscribe(() => {}))
}

async function advance(seconds: number) {
  const before = reads
  for (let t = 0; t < seconds * 10; t++) {
    jest.advanceTimersByTime(100)
    for (let i = 0; i < 20; i++) await Promise.resolve()
  }
  return reads - before
}

beforeEach(() => {
  stop?.()
  for (const end of watching.splice(0)) end()
  jest.advanceTimersByTime(60_000) // the last test's attention is over
  client = new QueryClient()
  client.mount()
  stop = watchPresence(client)
  reads = 0
  machine = { id: "m1", online: true, update: null }
})

test("reads every 3 s for 30 s after a page opens, then every 10 s", async () => {
  presenceMatters()
  watch(["machines", "personal"], presence.refetchInterval, true)
  expect(await advance(30.5)).toBe(10) // the first and one every 3 s, the last after 27 s
  await advance(10)
  expect(await advance(60)).toBe(6)
})

test("a changed answer and an action are followed closely at once, not after the slow timer", async () => {
  watch(["machines", "personal"], presence.refetchInterval, true)
  await advance(5)
  presenceMatters()
  expect(await advance(3.2)).toBe(1)
  await advance(40)
  machine = { ...machine, online: false }
  await advance(10)
  expect(await advance(10)).toBeGreaterThanOrEqual(3)
})

test("stays at 3 s while an update or a join is under way", async () => {
  watch(["machines", "personal"], presence.refetchInterval, true)
  const joined = awaitPresence()
  await advance(60)
  expect(await advance(30)).toBe(10)
  joined()
  await advance(45)
  expect(await advance(30)).toBe(3)
  machine = { ...machine, update: { state: "downloading" } }
  await advance(60)
  expect(await advance(30)).toBe(10)
})

test("a hidden tab reads nothing, and once when shown again", async () => {
  watch(["machines", "personal"], presence.refetchInterval, true)
  await advance(1)
  focusManager.setFocused(false)
  expect(await advance(60)).toBe(0)
  focusManager.setFocused(true)
  expect(await advance(1)).toBe(1)
  focusManager.setFocused(undefined)
})

test("a machine on a list the tab already reads is not read again, and follows the list", async () => {
  watch(["machines", "one", "m1"], machinePresence("m1"), false)
  await advance(1)
  watch(["machines", "personal"], presence.refetchInterval, true)
  await advance(41)
  machine = { ...machine, online: false }
  expect(await advance(10)).toBeLessThanOrEqual(4)
  expect(client.getQueryData<typeof machine>(["machines", "one", "m1"])?.online).toBe(false)
})
