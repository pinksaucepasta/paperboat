import { afterAll, afterEach, beforeAll, expect, test } from "bun:test"
import type { Envelope } from "@sentry/core"
import { renderToStaticMarkup } from "react-dom/server"
import { AccessLoginFallback, HandoffFailed, issueHandoff, Problem } from "@/components/access-login/access-login"
import { ApiError } from "@/lib/api"
import { reportShownError } from "@/lib/sentry-report"

const sent: Envelope[] = []
const Sentry = await import("@sentry/browser")
const { buildSentryOptions } = await import("@/lib/sentry-options")
beforeAll(() => {
  Sentry.init({
    // Its own options: the page's are one object for all test files, whose errors would use up its events per minute.
    ...buildSentryOptions("https://publickey@sentry.example.test/1", "test"),
    transport: () => ({
      send: async (envelope: Envelope) => {
        sent.push(envelope)
        return {}
      },
      flush: async () => true,
    }),
  })
})
afterAll(async () => {
  await Sentry.close()
})

const realFetch = globalThis.fetch
afterEach(() => (globalThis.fetch = realFetch))

const issued = {
  transaction_id: "t",
  handoff: "bah_test",
  callback_origin: "https://quiet-river.tunnel.example.test",
  expires_at: "2026-12-15T15:31:00Z",
  denied: false,
}
/** Answers each issue request with the next status in `statuses` (the last one repeats); counts the requests. */
function serve(...statuses: number[]) {
  const calls: number[] = []
  globalThis.fetch = (async () => {
    const status = statuses[Math.min(calls.length, statuses.length - 1)]
    calls.push(status)
    // Caddy's 502 for a reset upstream connection has no JSON body.
    return status === 200 ? Response.json({ data: issued }) : new Response("", { status })
  }) as unknown as typeof fetch
  return calls
}

test("an unanswered handoff request fails as a timeout instead of leaving the spinner up for good", async () => {
  // A server that never answers: the request ends only when its signal aborts.
  globalThis.fetch = ((_input: unknown, init?: RequestInit) =>
    new Promise((_, reject) =>
      init?.signal?.addEventListener("abort", () => reject(init.signal?.reason)),
    )) as typeof fetch
  const started = Date.now()
  const error = await issueHandoff("t", 30).catch((e: unknown) => e)
  expect(error).toBeInstanceOf(HandoffFailed)
  expect((error as HandoffFailed).last.code).toBe("timeout")
  expect(Date.now() - started).toBeLessThan(1000)
})

test("one reset proxy connection (502) is retried and the handoff still comes back (15 Dec)", async () => {
  const calls = serve(502, 200)
  expect(await issueHandoff("t", 5_000, [0, 0, 0])).toEqual(issued)
  expect(calls).toEqual([502, 200])
})

test("a network error and a 503 are retried; a 4xx answer and an unreadable answer are not", async () => {
  let n = 0
  globalThis.fetch = (async () => {
    if (n++ === 0) throw new TypeError("Failed to fetch")
    return n === 2 ? new Response("", { status: 503 }) : Response.json({ data: issued })
  }) as unknown as typeof fetch
  expect(await issueHandoff("t", 5_000, [0, 0, 0])).toEqual(issued)
  expect(n).toBe(3)

  const refused = serve(410, 200)
  expect(await issueHandoff("t", 5_000, [0, 0, 0]).catch((e: unknown) => e)).toBeInstanceOf(ApiError)
  expect(refused).toEqual([410])
  let unreadable = 0
  globalThis.fetch = (async () => (unreadable++, Response.json({ data: { handoff: 1 } }))) as unknown as typeof fetch
  const wrong = await issueHandoff("t", 5_000, [0, 0, 0]).catch((e: unknown) => e)
  expect((wrong as ApiError).code).toBe("invalid_response")
  expect(unreadable).toBe(1)
})

test("retry waits never outlast the 30 s budget: a long Retry-After, or an answer read after the budget ran out", async () => {
  let started = Date.now()
  globalThis.fetch = (async () =>
    new Response("", { status: 429, headers: { "retry-after": "600" } })) as unknown as typeof fetch
  expect(await issueHandoff("t", 50, [0, 0, 0]).catch((e: unknown) => e)).toBeInstanceOf(HandoffFailed)
  expect(Date.now() - started).toBeLessThan(1000)

  // The server answers 502 only after the budget is gone: no retry wait starts.
  started = Date.now()
  globalThis.fetch = (async () => {
    await new Promise((resolve) => setTimeout(resolve, 60))
    return new Response("", { status: 502 })
  }) as unknown as typeof fetch
  expect(await issueHandoff("t", 30, [5_000, 5_000, 5_000]).catch((e: unknown) => e)).toBeInstanceOf(HandoffFailed)
  expect(Date.now() - started).toBeLessThan(1000)
})

test("502 every time ends on the error page with a reference, and that reference reaches the tracker once", async () => {
  const calls = serve(502)
  const error = await issueHandoff("t", 5_000, [0, 0, 0]).catch((e: unknown) => e)
  expect(error).toBeInstanceOf(HandoffFailed)
  expect(calls).toEqual([502, 502, 502, 502])

  const page = renderToStaticMarkup(<Problem error={error as HandoffFailed} />)
  expect(page).toContain("Couldn’t sign you in")
  const reference = page.match(/support_[0-9a-f-]{36}/)?.[0]
  expect(reference).toBeDefined()

  sent.length = 0
  reportShownError(error) // the page's ErrorReference reports on mount; a re-render reports nothing more
  reportShownError(error)
  await Sentry.flush(2000)
  const events = sent.filter((envelope) => JSON.stringify(envelope).includes('"exception"'))
  expect(events.length).toBe(1)
  expect(JSON.stringify(events[0])).toContain(reference!)
})

test("the page's HTML is the brand screen with a spinner, not a blank page, until its script runs", () => {
  const html = renderToStaticMarkup(<AccessLoginFallback />)
  expect(html).toContain("brand-bar")
  expect(html).toContain("animate-spin")
})

test("a member whose team's SSO sign-in is due is led to it and back to the same tunnel", () => {
  const page = renderToStaticMarkup(
    <Problem error={new ApiError(403, "team_sso_required", "Use SSO.", { team_id: "acme" })} transaction="t1" />,
  )
  expect(page).toContain("Company sign-in")
  expect(page).toContain("/login/team/acme?return_to=%2F.paperboat%2Faccess%2Flogin%3Ftransaction_id%3Dt1")
})
