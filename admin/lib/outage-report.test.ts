import { afterEach, beforeEach, describe, expect, mock, test } from "bun:test"

// What the panel's server-side routes send to the tracker when the control plane or the status service cannot be reached:
// one event per streak, never the network error's text, and the operator still gets an honest 502 with a reference.
mock.module("server-only", () => ({}))
const events: { error: Error; tags: Record<string, string> }[] = []
let scopeTags: Record<string, string> = {}
mock.module("@sentry/core", () => ({
  withScope: (callback: (scope: { setTag: (key: string, value: string) => void }) => void) => {
    scopeTags = {}
    callback({ setTag: (key, value) => (scopeTags[key] = value) })
  },
  captureException: (error: Error) => events.push({ error, tags: scopeTags }),
}))
process.env.ADMIN_PAPERBOAT_SERVER_URL = "http://control.example.test"
process.env.ADMIN_ORIGIN = "https://admin.example.test"
process.env.STATUS_API_URL = "https://status.example.test"
process.env.STATUS_ADMIN_TOKEN = "status-token"

const relay = await import("@/app/api/v1/[...path]/route")
const status = await import("@/app/api/status/[...path]/route")
const { outageOver, reportOutage } = await import("@/lib/outage-report")

const realFetch = globalThis.fetch
let answer: (url: string) => Promise<Response>
const refused = () => Promise.reject(Object.assign(new TypeError("fetch failed"), { cause: { code: "ECONNREFUSED", message: "connect 10.0.0.7:8080" } }))
const context = (path: string[]) => ({ params: Promise.resolve({ path }) })
const cookie = { cookie: "pb-operator-session=s" }
const relayGet = () => relay.GET(new Request("https://admin.example.test/api/v1/operator/me", { headers: cookie }) as never, context(["operator", "me"]))
const statusState = () => status.GET(new Request("https://admin.example.test/api/status/state", { headers: cookie }) as never, context(["state"]))
const signedIn = () => Response.json({ data: { role: "admin", mfa: "verified" } })

beforeEach(() => {
  events.length = 0
  for (const site of ["admin-relay", "admin-status-me", "admin-status-provider", "x"]) outageOver(site)
  globalThis.fetch = ((input: Request | URL | string) => answer(String(input))) as typeof fetch
})
afterEach(() => {
  globalThis.fetch = realFetch
})

describe("one event per streak", () => {
  test("the first failure is captured, the rest of the streak is not, a success re-arms it", () => {
    reportOutage("x", new Error("a"))
    reportOutage("x", new Error("b"))
    expect(events).toHaveLength(1)
    outageOver("x")
    reportOutage("x", new Error("c"))
    expect(events).toHaveLength(2)
  })

  test("the event carries a fixed sentence, the site, the errno name and no network text", () => {
    reportOutage("x", { cause: { code: "ECONNREFUSED", message: "connect 10.0.0.7:8080" } })
    expect(events[0].error.message).toBe("An upstream did not answer (x).")
    expect(events[0].tags).toEqual({ site: "x", cause_code: "ECONNREFUSED" })
    expect(String(events[0].error.stack)).toContain("outage-report.test.ts")
    expect(JSON.stringify([events[0].error, events[0].tags])).not.toContain("10.0.0.7")
  })
})

describe("the panel's sites", () => {
  test("an unreachable control plane is a 502 with a reference, reported once per streak", async () => {
    answer = refused
    for (let i = 0; i < 3; i++) {
      const response = await relayGet()
      expect(response.status).toBe(502)
      const body = (await response.json()) as { error: { support_reference: string } }
      expect(body.error.support_reference).toMatch(/^support_/)
      expect(response.headers.get("support-reference")).toBe(body.error.support_reference)
    }
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("admin-relay")
    expect(events[0].tags.support_reference).toMatch(/^support_/)
    answer = () => Promise.resolve(Response.json({ data: {} }))
    expect((await relayGet()).status).toBe(200)
    answer = refused
    await relayGet()
    expect(events).toHaveLength(2)
  })

  test("a status call whose /operator/me fetch throws is a 502 and reported once", async () => {
    answer = refused
    for (let i = 0; i < 2; i++) expect((await statusState()).status).toBe(502)
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("admin-status-me")
  })

  test("a status service that answers a fault is reported once, a 4xx is not", async () => {
    answer = (url) => Promise.resolve(url.includes("/v1/operator/me") ? signedIn() : Response.json({ error: "boom" }, { status: 500 }))
    for (let i = 0; i < 2; i++) expect((await statusState()).status).toBe(500)
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("admin-status-provider")
    events.length = 0
    outageOver("admin-status-provider")
    answer = (url) => Promise.resolve(url.includes("/v1/operator/me") ? signedIn() : Response.json({ error: "bad" }, { status: 400 }))
    expect((await statusState()).status).toBe(400)
    expect(events).toHaveLength(0)
  })
})
