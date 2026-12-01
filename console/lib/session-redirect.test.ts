import { afterEach, expect, test } from "bun:test"
import { leaveGraceMs, noteLeaving, signInDelay, untilNotLeaving, watchLeaving } from "@/lib/session-redirect"

afterEach(() => noteLeaving(0))

test("no navigation in flight: the sign-in redirect goes now", () => {
  expect(signInDelay(Date.now())).toBe(0)
})

test("a navigation in flight holds the redirect until its grace ends", () => {
  noteLeaving(1_000)
  expect(signInDelay(1_000)).toBe(leaveGraceMs)
  expect(signInDelay(1_000 + leaveGraceMs - 1)).toBe(1)
  expect(signInDelay(1_000 + leaveGraceMs)).toBe(0)
})

test("untilNotLeaving waits out the grace, then returns", async () => {
  noteLeaving(Date.now())
  const waits: number[] = []
  await untilNotLeaving(async (ms) => {
    waits.push(ms)
    noteLeaving(Date.now() - leaveGraceMs) // time passes
  })
  expect(waits.length).toBe(1)
  expect(waits[0]).toBeGreaterThan(0)
})

type Listener = (event: Event) => void
function target() {
  const listeners: Record<string, Listener> = {}
  return { listeners, addEventListener: (type: string, listener: Listener) => void (listeners[type] = listener) }
}
const navigate = (props: object) => Object.assign(new Event("navigate"), props)

test("cross-document navigations are noted, same-document ones and downloads are not", () => {
  const navigation = target()
  const win = target()
  watchLeaving({ ...win, navigation })
  expect(win.listeners.beforeunload).toBeUndefined()
  navigation.listeners.navigate(navigate({ destination: { sameDocument: true } }))
  expect(signInDelay(Date.now())).toBe(0)
  navigation.listeners.navigate(navigate({ destination: { sameDocument: false }, downloadRequest: "a.csv" }))
  expect(signInDelay(Date.now())).toBe(0)
  navigation.listeners.navigate(navigate({ destination: { sameDocument: false }, downloadRequest: null }))
  expect(signInDelay(Date.now())).toBeGreaterThan(0)
})

test("without the Navigation API, beforeunload is noted", () => {
  const win = target()
  watchLeaving(win)
  win.listeners.beforeunload(new Event("beforeunload"))
  expect(signInDelay(Date.now())).toBeGreaterThan(0)
})
