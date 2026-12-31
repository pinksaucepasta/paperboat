import { afterAll, expect, mock, test } from "bun:test"

mock.module("server-only", () => ({}))
process.env.ADMIN_PAPERBOAT_SERVER_URL = "http://control.example.test"
process.env.ADMIN_ORIGIN = "https://admin.example.test"
const relay = await import("@/app/api/v1/[...path]/route")

const realFetch = globalThis.fetch
afterAll(() => void (globalThis.fetch = realFetch))

// A session that is still alive needs its CSRF token for everything, also for the next try to sign out.
test("the CSRF token goes only when the server ended the session", async () => {
  const url = "https://admin.example.test/api/v1/operator/logout"
  for (const [status, cleared] of [
    [200, true],
    [403, false],
    [429, false],
    [503, false],
  ] as const) {
    globalThis.fetch = (async () => Response.json({}, { status })) as unknown as typeof fetch
    const request = new Request(url, { method: "POST", headers: { origin: "https://admin.example.test" } })
    const answer = await relay.POST(Object.assign(request, { nextUrl: new URL(url) }) as never, {
      params: Promise.resolve({ path: ["operator", "logout"] }),
    })
    expect(answer.status).toBe(status)
    expect(answer.headers.getSetCookie().some((cookie) => cookie.startsWith("pb-admin-csrf=;"))).toBe(cleared)
  }
})

// The code makes the pending session a new one with its own CSRF token, which the page never sees.
test("the second factor's answer renews the CSRF cookie", async () => {
  for (const step of ["mfa/verify", "mfa/enroll/confirm"]) {
    const url = `https://admin.example.test/api/v1/operator/${step}`
    globalThis.fetch = (async () =>
      Response.json({ data: { mfa: "verified", csrf_token: "new" } })) as unknown as typeof fetch
    const request = new Request(url, { method: "POST", headers: { origin: "https://admin.example.test" }, body: "{}" })
    const answer = await relay.POST(Object.assign(request, { nextUrl: new URL(url) }) as never, {
      params: Promise.resolve({ path: ["operator", ...step.split("/")] }),
    })
    expect(answer.headers.getSetCookie().some((cookie) => cookie.startsWith("pb-admin-csrf=new;"))).toBe(true)
    expect(await answer.json()).toEqual({ data: { mfa: "verified" } })
  }
})
