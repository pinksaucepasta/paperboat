import { afterEach, expect, mock, test } from "bun:test"

mock.module("server-only", () => ({}))
const nextServer = await import("next/server")
mock.module("next/server", () => ({ ...nextServer, connection: async () => {} })) // outside a request scope it throws
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
process.env.WORKOS_REDIRECT_URI = "http://console.example.test/auth/callback"
process.env.WORKOS_CLIENT_ID = "client_test"
const { ApiError, api, optionalMe, resetSigningInForTests } = await import("@/lib/api")
const { recordingLoadError } = await import("@/lib/recordings")
const { GET: callback } = await import("@/app/auth/callback/route")
const { GET: signIn } = await import("@/app/auth/sign-in/route")
const { useOutageSink } = await import("@/lib/outage-report")

// The invariant: when the server answered, the reference shown = the one sent to the tracker = the server's.
const server = "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64"
const other = "support_11111111-2222-4333-8444-555555555555"
const realFetch = globalThis.fetch
const realWindow = (globalThis as { window?: unknown }).window
afterEach(() => {
  resetSigningInForTests()
  useOutageSink()
  globalThis.fetch = realFetch
  ;(globalThis as { window?: unknown }).window = realWindow
})

const answer = (...responses: (() => Response)[]) => {
  const queue = [...responses]
  globalThis.fetch = (async () => queue.shift()!()) as unknown as typeof fetch
}
const failure = (request: Promise<unknown>) =>
  request.then(
    () => {
      throw new Error("expected the request to fail")
    },
    (error: unknown) => error as InstanceType<typeof ApiError>,
  )
const headerOnly = (status: number) => () => new Response(null, { status, headers: { "support-reference": server } })

test("a session that ended keeps the reference of the /me answer that said so", async () => {
  ;(globalThis as { window?: unknown }).window = { location: { pathname: "/auth/x", search: "", assign() {} } }
  answer(headerOnly(401), headerOnly(401))
  const error = await failure(api("machines"))
  expect(error.code).toBe("unauthenticated")
  expect(error.reference).toBe(server)
})

test("a 401 on an unknown path keeps the reference of that answer", async () => {
  ;(globalThis as { window?: unknown }).window = { location: { pathname: "/", search: "", assign() {} } }
  answer(
    () => new Response(null, { status: 401, headers: { "support-reference": other } }),
    () => new Response(null, { status: 200 }),
  )
  const error = await failure(api("nothing-here"))
  expect(error.status).toBe(404)
  expect(error.reference).toBe(other)
})

test("an answer that does not match the API document keeps the server's header reference", async () => {
  answer(() => Response.json({ data: { not: "a me" } }, { headers: { "support-reference": server } }))
  const error = await failure(api("me"))
  expect(error.code).toBe("invalid_response")
  expect(error.reference).toBe(server)
})

test("an optional /me outage keeps the server's reference from the body, else the header", async () => {
  answer(() =>
    Response.json(
      { error: { code: "x", support_reference: server } },
      { status: 503, headers: { "support-reference": other } },
    ),
  )
  expect((await failure(optionalMe())).reference).toBe(server)
  answer(headerOnly(503))
  expect((await failure(optionalMe())).reference).toBe(server)
})

test("a recording refusal worded by the console keeps the reference of the answer", () => {
  const original = new ApiError(403, "recording_forbidden", "x", undefined, undefined, {
    reference: server,
    requestId: "req_1",
  })
  const shown = recordingLoadError(original) as InstanceType<typeof ApiError>
  expect(shown).not.toBe(original)
  expect(shown.reference).toBe(server)
  expect(shown.requestId).toBe("req_1")
  const unrelated = new Error("boom")
  expect(recordingLoadError(unrelated)).toBe(unrelated)
})

const callbackUrl = "http://console.example.test/auth/callback?code=c&state=s"
const location = (response: Response) => new URL(response.headers.get("location")!)

test("a failed sign-in callback hands the server's reference to the failed page, for any failure", async () => {
  answer(() => Response.json({ error: { code: "internal", support_reference: server } }, { status: 500 }))
  const events: Record<string, string>[] = []
  useOutageSink((_error, tags) => events.push(tags))
  const generic = location(await callback(new Request(callbackUrl)))
  expect(generic.pathname).toBe("/auth/failed")
  expect(generic.searchParams.get("ref")).toBe(server)
  expect(events).toEqual([]) // the server reports what it answered

  answer(() => Response.json({ error: { code: "account_banned", support_reference: other } }, { status: 403 }))
  const banned = location(await callback(new Request(callbackUrl)))
  expect(banned.searchParams.get("reason")).toBe("account_banned")
  expect(banned.searchParams.get("ref")).toBe(other)
})

test("a sign-in start the server failed shows the server's reference", async () => {
  answer(headerOnly(503))
  const events: Record<string, string>[] = []
  useOutageSink((_error, tags) => events.push(tags))
  const failed = location(await signIn(new Request("http://console.example.test/auth/sign-in")))
  expect(failed.pathname).toBe("/auth/failed")
  expect(failed.searchParams.get("ref")).toBe(server)
  expect(events).toEqual([]) // the server reports what it answered
})

test("a proxy's 502 while the server is down is an outage, reported once", async () => {
  const proxy = () => new Response("Bad Gateway", { status: 502 })
  const events: Record<string, string>[] = []
  useOutageSink((_error, tags) => events.push(tags))
  for (const [site, visit] of [
    ["auth-sign-in", () => signIn(new Request("http://console.example.test/auth/sign-in"))],
    ["auth-callback", () => callback(new Request(callbackUrl))],
  ] as const) {
    events.length = 0
    answer(proxy, proxy)
    expect(location(await visit()).pathname).toBe("/auth/failed")
    await visit()
    expect(events).toEqual([{ site }])
  }
})
