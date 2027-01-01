import { afterEach, beforeEach, describe, expect, mock, test } from "bun:test"

// What each server-side site sends to the tracker when the control plane cannot be reached: one event per streak, never the
// network error's text, and the page still gets its honest answer (503 / redirect).
mock.module("server-only", () => ({}))
const nextServer = await import("next/server") // mock.module is process-wide: keep every export the other test files use
mock.module("next/server", () => ({ ...nextServer, connection: async () => {} }))
const events: { error: Error; tags: Record<string, string> }[] = []
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
process.env.WORKOS_REDIRECT_URI = "https://console.example.test/auth/callback"
process.env.WORKOS_CLIENT_ID = "client_test"

const relay = await import("@/app/api/v1/[...path]/route")
const signIn = await import("@/app/auth/sign-in/route")
const callback = await import("@/app/auth/callback/route")
const signOut = await import("@/app/auth/sign-out/route")
const { outageOver, reportOutage, useOutageSink } = await import("@/lib/outage-report")

let clock = 0
const realFetch = globalThis.fetch
let answer: () => Promise<Response>
const refused = () =>
  Promise.reject(
    Object.assign(new TypeError("fetch failed"), { cause: { code: "ECONNREFUSED", message: "connect 10.0.0.7:8080" } }),
  )
const context = (path: string[]) => ({ params: Promise.resolve({ path }) })
const post = () =>
  relay.POST(
    new Request("https://console.example.test/api/v1/machines", {
      method: "POST",
      headers: { origin: "https://console.example.test", cookie: "pb-dev-session=s" },
      body: "{}",
    }) as never,
    context(["machines"]),
  )
const get = () => relay.GET(new Request("https://console.example.test/api/v1/machines") as never, context(["machines"]))

beforeEach(() => {
  events.length = 0
  clock += 1e9 // each test starts long after the last one: the per-site cooldown does not carry over
  useOutageSink(
    (error, tags) => events.push({ error, tags }),
    () => clock,
  )
  globalThis.fetch = (() => answer()) as unknown as typeof fetch
})
afterEach(() => {
  useOutageSink()
  globalThis.fetch = realFetch
})

describe("one event per streak", () => {
  test("the first failure is captured, the rest of the streak is not, a success re-arms it", () => {
    reportOutage("x", new Error("a"))
    reportOutage("x", new Error("b"))
    reportOutage("x", new Error("c"))
    expect(events).toHaveLength(1)
    outageOver("x")
    clock += 61_000
    reportOutage("x", new Error("d"))
    expect(events).toHaveLength(2)
  })

  test("the event carries a fixed sentence, the errno name and no network text", () => {
    reportOutage("x", { cause: { code: "ECONNREFUSED", message: "connect 10.0.0.7:8080" } })
    const [{ error }] = events
    expect(error.name).toBe("UpstreamUnavailable")
    expect(error.message).toBe("An upstream did not answer (x).")
    expect(String(error.stack)).toContain("outage-report.test.ts")
    expect(JSON.stringify([error, events[0].tags])).not.toContain("10.0.0.7")
    expect(events[0].tags).toEqual({ site: "x", cause_code: "ECONNREFUSED" })
  })
})

describe("the console's sites", () => {
  test("a CSRF fetch that throws is reported once and the user gets the 503 with a reference", async () => {
    answer = refused
    for (let i = 0; i < 200; i++) {
      const response = await post()
      expect(response.status).toBe(503)
      expect(((await response.json()) as { error: { support_reference: string } }).error.support_reference).toMatch(
        /^support_/,
      )
    }
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("relay-csrf")
  })

  test("a control plane that cannot be reached is reported once per streak at the relay", async () => {
    answer = refused
    for (let i = 0; i < 200; i++) expect((await get()).status).toBe(503)
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("relay-upstream")
    answer = () => Promise.resolve(Response.json({ data: [] }))
    expect((await get()).status).toBe(200)
    clock += 61_000
    answer = refused
    expect((await get()).status).toBe(503)
    expect(events).toHaveLength(2)
  })

  test("a sign-in whose control-plane fetch throws redirects to /auth/failed and is reported once", async () => {
    answer = refused
    for (let i = 0; i < 200; i++) {
      const response = await signIn.GET(new Request("https://console.example.test/auth/sign-in"))
      expect(response.status).toBe(302)
      expect(response.headers.get("location")).toContain("/auth/failed")
    }
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("auth-sign-in")
  })

  test("a self-hosted server has its own page for a sign-in that cannot start", async () => {
    answer = refused
    process.env.PAPERBOAT_SELF_HOSTED = "true"
    const window = globalThis.window
    // @ts-expect-error -- the route runs on the server, where the setting comes from the environment
    delete globalThis.window
    try {
      const response = await signIn.GET(new Request("https://console.example.test/auth/sign-in"))
      expect(new URL(response.headers.get("location")!).pathname).toBe("/login/failed")
    } finally {
      delete process.env.PAPERBOAT_SELF_HOSTED
      if (window) globalThis.window = window
    }
  })

  test("a sign-out that cannot end the session leads to its own page", async () => {
    const leave = (origin: string) =>
      signOut.POST(new Request("https://console.example.test/auth/sign-out", { method: "POST", headers: { origin } }))
    for (const [failure, origin] of [
      [refused, "https://console.example.test"],
      [() => Promise.resolve(new Response(null, { status: 502 })), "https://console.example.test"],
      [refused, "null"],
    ] as const) {
      answer = failure
      const response = await leave(origin)
      expect(response.status).toBe(303)
      expect(response.headers.get("location")).toBe("https://console.example.test/auth/sign-out-failed")
    }
  })

  test("a callback whose control-plane fetch throws redirects to /auth/failed and is reported once", async () => {
    answer = refused
    for (let i = 0; i < 200; i++) {
      const response = await callback.GET(new Request("https://console.example.test/auth/callback?code=c&state=s"))
      expect(response.headers.get("location")).toContain("/auth/failed")
    }
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("auth-callback")
  })

  test("a browser that goes away mid-request is not an outage and logs no failure", async () => {
    const controller = new AbortController()
    answer = () => {
      controller.abort()
      return refused()
    }
    const logged: unknown[] = []
    const realError = console.error
    console.error = (...line: unknown[]) => logged.push(line)
    try {
      const response = await relay.GET(
        new Request("https://console.example.test/api/v1/machines", { signal: controller.signal }) as never,
        context(["machines"]),
      )
      expect(response.status).toBe(503)
    } finally {
      console.error = realError
    }
    expect(events).toHaveLength(0)
    expect(logged).toHaveLength(0)
  })

  test("a sign-in answered with garbage is reported once however often it repeats", async () => {
    answer = () => Promise.resolve(new Response("not json", { status: 200 }))
    for (let i = 0; i < 200; i++) {
      const response = await signIn.GET(new Request("https://console.example.test/auth/sign-in"))
      expect(response.headers.get("location")).toContain("/auth/failed")
    }
    expect(events).toHaveLength(1)
    expect(events[0].error.message).toContain("auth-sign-in")
  })
})

describe("test isolation", () => {
  test("a new sink forgets the streaks and cooldowns another clock stamped (a test file that ran first)", () => {
    useOutageSink(
      (error, tags) => events.push({ error, tags }),
      () => 1.7e12,
    ) // another file's real epoch milliseconds
    reportOutage("auth-callback", new Error("a"))
    useOutageSink(
      (error, tags) => events.push({ error, tags }),
      () => clock,
    )
    reportOutage("auth-callback", new Error("b"))
    expect(events).toHaveLength(2)
  })
})

describe("flapping", () => {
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
  const response = await get()
  expect(response.status).toBe(503)
})

// An export holds up to a million rows: it passes on as it comes.
test("an export streams on, not read whole first", async () => {
  const rows = new ReadableStream({ start: (controller) => controller.enqueue(new TextEncoder().encode("a,b\n")) })
  answer = async () => new Response(rows, { headers: { "content-type": "text/csv; charset=utf-8" } })
  const first = await (await get()).body!.getReader().read()
  expect(new TextDecoder().decode(first.value)).toBe("a,b\n")
})
