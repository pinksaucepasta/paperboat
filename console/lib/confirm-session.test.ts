import { afterEach, expect, test } from "bun:test"

const { api, confirmSession, resetSigningInForTests } = await import("@/lib/api")
const realFetch = globalThis.fetch
const realWindow = (globalThis as { window?: unknown }).window
afterEach(() => {
  resetSigningInForTests()
  globalThis.fetch = realFetch
  ;(globalThis as { window?: unknown }).window = realWindow
})

test("reads failing together share one /me check", async () => {
  let calls = 0
  globalThis.fetch = (async () => {
    calls++
    await new Promise((resolve) => setTimeout(resolve, 10))
    return new Response(null, { status: 200 })
  }) as unknown as typeof fetch
  await Promise.all([confirmSession(), confirmSession(), confirmSession()])
  expect(calls).toBe(1)
  // Once settled, a later 401 checks again.
  await confirmSession()
  expect(calls).toBe(2)
})

// G-02: an ended session redirects only from the page the request started on.
function fakeWindow(path: string) {
  const assigned: string[] = []
  const location = { pathname: path, search: "", assign: (url: string) => assigned.push(url) }
  ;(globalThis as { window?: unknown }).window = { location }
  return { location, assigned }
}
function endedSession(onFetch?: () => void) {
  globalThis.fetch = (async () => {
    onFetch?.()
    return new Response(null, { status: 401 })
  }) as unknown as typeof fetch
}

test("401 after the browser moved on does not start a second sign-in", async () => {
  const w = fakeWindow("/")
  endedSession(() => {
    w.location.pathname = "/auth/sign-in"
    w.location.search = "?return_to=%2Fusage"
  })
  await expect(api("me")).rejects.toThrow()
  expect(w.assigned).toEqual([])
})

test("401 on a page under /auth/ does not redirect", async () => {
  const w = fakeWindow("/auth/callback")
  endedSession()
  await expect(api("me")).rejects.toThrow()
  expect(w.assigned).toEqual([])
})

test("an ended session waits for a navigation already leaving before sending its own sign-in", async () => {
  const { noteLeaving, leaveGraceMs } = await import("@/lib/session-redirect")
  const w = fakeWindow("/")
  endedSession()
  noteLeaving(Date.now() - leaveGraceMs + 50) // a click to another page started a moment ago
  const settled = confirmSession("/").catch((error) => error)
  await new Promise((resolve) => setTimeout(resolve, 10))
  expect(w.assigned).toEqual([]) // the navigation in flight keeps its own return path
  expect(((await settled) as { status: number }).status).toBe(401)
  expect(w.assigned).toEqual(["/auth/sign-in?return_to=%2F"]) // it never left: sign-in goes out after the grace
  noteLeaving(0)
})

test("a navigation that left during the wait gets no second sign-in", async () => {
  const { noteLeaving, leaveGraceMs } = await import("@/lib/session-redirect")
  const w = fakeWindow("/")
  endedSession()
  noteLeaving(Date.now() - leaveGraceMs + 50)
  const settled = confirmSession("/").catch((error) => error)
  w.location.pathname = "/auth/sign-in" // the navigation committed to the proxy's sign-in redirect
  expect(((await settled) as { status: number }).status).toBe(401)
  expect(w.assigned).toEqual([])
  noteLeaving(0)
})

test("401 on an unchanged page redirects once, back to that page", async () => {
  const w = fakeWindow("/usage")
  endedSession()
  await Promise.all([api("me").catch(() => {}), api("billing/workspaces/personal").catch(() => {})])
  await api("me").catch(() => {})
  expect(w.assigned).toEqual(["/auth/sign-in?return_to=%2Fusage"])
})
