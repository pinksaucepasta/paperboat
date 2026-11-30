import { afterEach, expect, test } from "bun:test"

const { api, confirmSession } = await import("@/lib/api")
const realFetch = globalThis.fetch
const realWindow = (globalThis as { window?: unknown }).window
afterEach(() => {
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

test("401 on an unchanged page redirects once, back to that page", async () => {
  const w = fakeWindow("/usage")
  endedSession()
  await Promise.all([api("me").catch(() => {}), api("billing/workspaces/personal").catch(() => {})])
  await api("me").catch(() => {})
  expect(w.assigned).toEqual(["/auth/sign-in?return_to=%2Fusage"])
})
