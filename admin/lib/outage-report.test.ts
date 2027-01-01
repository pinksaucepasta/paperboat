import { afterEach, beforeEach, describe, expect, mock, test } from "bun:test"

// What the panel's server-side routes send to the tracker when the control plane or the status service cannot be reached:
// one event per streak, never the network error's text, and the operator still gets an honest 502 with a reference.
mock.module("server-only", () => ({}))
const events: { error: Error; tags: Record<string, string> }[] = []
process.env.ADMIN_PAPERBOAT_SERVER_URL = "http://control.example.test"
process.env.ADMIN_ORIGIN = "https://admin.example.test"
process.env.STATUS_API_URL = "https://status.example.test"
process.env.STATUS_ADMIN_TOKEN = "status-token"

const relay = await import("@/app/api/v1/[...path]/route")
const status = await import("@/app/api/status/[...path]/route")
const { outageOver, reportOutage, useOutageSink } = await import("@/lib/outage-report")

let clock = 0
const realFetch = globalThis.fetch
let answer: (url: string) => Promise<Response>
const refused = () =>
  Promise.reject(
    Object.assign(new TypeError("fetch failed"), { cause: { code: "ECONNREFUSED", message: "connect 10.0.0.7:8080" } }),
  )
const context = (path: string[]) => ({ params: Promise.resolve({ path }) })
const cookie = { cookie: "pb-operator-session=s" }
// The routes read `nextUrl` as Next's NextRequest does.
const asNext = (url: string) => Object.assign(new Request(url, { headers: cookie }), { nextUrl: new URL(url) }) as never
const relayGet = () => relay.GET(asNext("https://admin.example.test/api/v1/operator/me"), context(["operator", "me"]))
const statusState = () => status.GET(asNext("https://admin.example.test/api/status/state"), context(["state"]))
const signedIn = () => Response.json({ data: { role: "admin", mfa: "verified" } })

beforeEach(() => {
  events.length = 0
  clock += 1e9 // each test starts long after the last one: the per-site cooldown does not carry over
  useOutageSink(
    (error, tags) => events.push({ error, tags }),
    () => clock,
  )
  for (const site of ["admin-relay", "admin-status-me", "admin-status-provider", "x"]) outageOver(site)
  globalThis.fetch = ((input: Request | URL | string) => answer(String(input))) as unknown as typeof fetch
})
afterEach(() => {
  useOutageSink()
  globalThis.fetch = realFetch
})

describe("one event per streak", () => {
  test("the first failure is captured, the rest of the streak is not, a success re-arms it", () => {
    reportOutage("x", new Error("a"))
    reportOutage("x", new Error("b"))
    expect(events).toHaveLength(1)
    outageOver("x")
    clock += 61_000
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

describe("the problems of our own production", () => {
  const mute = (origin: string, seq = "7") =>
    status.POST(
      new Request(`https://admin.example.test/api/status/problems/${seq}/mute`, {
        method: "POST",
        headers: { ...cookie, origin },
        body: '{"muted":true}',
      }) as never,
      context(["problems", seq, "mute"]),
    )
  const as = (role: string, calls: string[]) => (url: string) => {
    calls.push(url)
    return Promise.resolve(
      url.endsWith("/v1/operator/me")
        ? Response.json({ data: { role, mfa: "verified" } })
        : Response.json({ open: [], at: 1 }),
    )
  }

  test("admin and operations read them; support and billing never reach the service", async () => {
    for (const [role, code] of [
      ["admin", 200],
      ["operations", 200],
      ["support", 403],
      ["billing", 403],
    ] as const) {
      const calls: string[] = []
      answer = as(role, calls)
      const response = await status.GET(asNext("https://admin.example.test/api/status/problems"), context(["problems"]))
      expect(response.status).toBe(code)
      expect(calls.includes("https://status.example.test/api/admin/problems")).toBe(code === 200)
    }
  })

  test("muting needs the panel's own origin and a problem's number", async () => {
    const calls: string[] = []
    answer = as("admin", calls)
    expect((await mute("https://evil.example.test")).status).toBe(403)
    expect((await mute("https://admin.example.test", "..")).status).toBe(404)
    expect(calls).toHaveLength(0)
    expect((await mute("https://admin.example.test")).status).toBe(200)
    expect(calls.at(-1)).toBe("https://status.example.test/api/admin/problems/7/mute")
  })
})

describe("the panel's sites", () => {
  test("an unreachable control plane is a 502 with a reference, reported once per streak", async () => {
    answer = refused
    for (let i = 0; i < 200; i++) {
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
    clock += 61_000
    answer = refused
    await relayGet()
    expect(events).toHaveLength(2)
  })

  test("a status call whose /operator/me fetch throws is a 502 and reported once", async () => {
    answer = refused
    for (let i = 0; i < 200; i++) expect((await statusState()).status).toBe(502)
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("admin-status-me")
  })

  test("a status service that answers a fault is reported once, a 4xx is not", async () => {
    answer = (url) =>
      Promise.resolve(url.includes("/v1/operator/me") ? signedIn() : Response.json({ error: "boom" }, { status: 500 }))
    for (let i = 0; i < 200; i++) expect((await statusState()).status).toBe(500)
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("admin-status-provider")
    events.length = 0
    outageOver("admin-status-provider")
    answer = (url) =>
      Promise.resolve(url.includes("/v1/operator/me") ? signedIn() : Response.json({ error: "bad" }, { status: 400 }))
    expect((await statusState()).status).toBe(400)
    expect(events).toHaveLength(0)
  })
})

describe("flapping and hang-ups", () => {
  test("an endpoint that keeps failing while others work still sends one event a minute", () => {
    for (let i = 0; i < 200; i++) {
      reportOutage("x", new Error("a"))
      outageOver("x")
    }
    expect(events).toHaveLength(1)
    clock += 61_000
    reportOutage("x", new Error("a"))
    expect(events).toHaveLength(2)
  })

  test("a browser that goes away mid-request is not an outage", async () => {
    const controller = new AbortController()
    answer = () => {
      controller.abort()
      return refused()
    }
    const url = "https://admin.example.test/api/v1/operator/me"
    const request = Object.assign(new Request(url, { headers: cookie, signal: controller.signal }), {
      nextUrl: new URL(url),
    }) as never
    expect((await relay.GET(request, context(["operator", "me"]))).status).toBe(502)
    expect(events).toHaveLength(0)
  })

  test("a status service that answers 4xx ends its streak", async () => {
    answer = (url) =>
      Promise.resolve(url.includes("/v1/operator/me") ? signedIn() : Response.json({ error: "boom" }, { status: 500 }))
    await statusState()
    expect(events).toHaveLength(1)
    answer = (url) =>
      Promise.resolve(url.includes("/v1/operator/me") ? signedIn() : Response.json({ error: "bad" }, { status: 400 }))
    await statusState()
    clock += 61_000
    answer = (url) =>
      Promise.resolve(url.includes("/v1/operator/me") ? signedIn() : Response.json({ error: "boom" }, { status: 500 }))
    await statusState()
    expect(events).toHaveLength(2)
  })
  test("a real outage right after a blip is reported once the cooldown has passed", () => {
    reportOutage("x", new Error("a")) // the blip
    outageOver("x")
    clock += 10_000
    reportOutage("x", new Error("a")) // the outage starts inside the cooldown: not sent, not marked failing
    expect(events).toHaveLength(1)
    clock += 61_000
    for (let i = 0; i < 200; i++) reportOutage("x", new Error("a"))
    expect(events).toHaveLength(2)
  })
})

// A server that restarts while it answers: the page gets the outage's answer, not half of one it would report.
test("an answer cut short is the outage, not half an answer", async () => {
  const cut = new ReadableStream({
    start: (controller) => controller.error(new TypeError("terminated")),
  })
  answer = async () => new Response(cut, { status: 200, headers: { "content-type": "application/json" } })
  const response = await relayGet()
  expect(response.status).toBe(502)
})

// A large answer that is no JSON passes on as it comes.
test("a download streams on, not read whole first", async () => {
  const rows = new ReadableStream({ start: (controller) => controller.enqueue(new TextEncoder().encode("a,b\n")) })
  answer = async () => new Response(rows, { headers: { "content-type": "text/csv; charset=utf-8" } })
  const first = await (await relayGet()).body!.getReader().read()
  expect(new TextDecoder().decode(first.value)).toBe("a,b\n")
})
