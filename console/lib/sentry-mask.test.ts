import { afterAll, beforeAll, expect, test } from "bun:test"
import type { Envelope } from "@sentry/core"

/**
 * Mirrors cli/internal/diagnostics' redaction tests: every secret below is put where an SDK would collect it (the
 * error text, extra data, user, request, breadcrumbs, tags, contexts) and none may be in what is sent.
 */
const secrets = {
  terminal: "ls -la /home/user/private-notes; cat hunter2-password",
  envValue: "hunter2-ENVVALUE-4eC39HqLyjWDarjtT1zdp7dc",
  fileName: "quarterly-board-report.pdf",
  url: "https://console.example.test/terminals/term_abc123?code=JOINCODE9X&email=person@example.test",
  joinCode: "7KQ4M2XZ",
  email: "person@example.test",
  token: "pb_tok_0123456789abcdef0123456789abcdef",
}
const reference = "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64"
const sent: Envelope[] = []

process.env.NEXT_PUBLIC_SENTRY_DSN = "https://publickey@sentry.example.test/1"
// Bun resolves @sentry/nextjs to its Bun build (needs @sentry/bun); the browser SDK is the client path under test.
const Sentry = await import("@sentry/browser")
const { buildSentryOptions, parseRate, defaultTracesSampleRate } = await import("@/lib/sentry-options")
// Generous budgets: the tests here send many events in one minute; the flood tests (sentry-flood.test.ts) use the real ones.
const sentryOptions = buildSentryOptions(process.env.NEXT_PUBLIC_SENTRY_DSN, "test", 1, { eventsPerMinute: 1000, transactionsPerMinute: 1000 })
const { scrubFile, scrubText } = await import("@/lib/sentry-mask")
const { errorReference } = await import("@/lib/error-reference")
const { ApiError } = await import("@/lib/api")
const { UpstreamUnavailable } = await import("@/lib/outage-report")

beforeAll(() => {
  Sentry.init({
    ...sentryOptions,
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

const leaked = (blob: string) =>
  Object.entries(secrets)
    .filter(([, value]) => blob.includes(value))
    .map(([name]) => name)
const contaminate = (scope: import("@sentry/core").Scope) => {
  scope.setUser({ id: "u1", email: secrets.email, ip_address: "203.0.113.9" })
  scope.setExtra("pane", secrets.terminal)
  scope.setExtra("env", secrets.envValue)
  scope.setTag("file", secrets.fileName)
  scope.setTag("join", secrets.joinCode)
  scope.setContext("page", { url: secrets.url, token: secrets.token })
  scope.addBreadcrumb({ category: "console", message: secrets.terminal, data: { url: secrets.url } })
  scope.setSDKProcessingMetadata({
    normalizedRequest: { url: secrets.url, headers: { authorization: `Bearer ${secrets.token}` } },
  })
}
async function capture(error: unknown): Promise<string> {
  sent.length = 0
  Sentry.withScope((scope) => {
    contaminate(scope)
    Sentry.captureException(error)
  })
  await Sentry.flush(2000)
  return JSON.stringify(sent)
}

test("an error the console wrote leaks no secret from its text, scope, request or breadcrumbs, and keeps its reference", async () => {
  const error = new ApiError(
    503,
    "unavailable",
    `Couldn’t open ${secrets.fileName} at ${secrets.url} for ${secrets.email} with ${secrets.token} using code ${secrets.joinCode}`,
    undefined,
    undefined,
    { reference, requestId: "request_7" },
  )
  const blob = await capture(error)
  expect(blob).toContain("Couldn’t open [file] at [url] for [email]") // sent, scrubbed
  expect(leaked(blob)).toEqual([])
  expect(blob).toContain(reference)
  expect(blob).toContain("request_7")
  expect(blob).not.toContain("203.0.113.9")
})

test("another error sends its type and stack but not its text, which can quote its input", async () => {
  const blob = await capture(
    new SyntaxError(`Unexpected token in JSON: ${secrets.terminal} ${secrets.envValue} ${secrets.joinCode}`),
  )
  expect(blob).toContain("SyntaxError")
  expect(leaked(blob)).toEqual([])
  expect(blob).toMatch(/"support_reference":"support_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}"/)
})

test("a render error sends Next's digest as its own tag, and the shown reference as support_reference", async () => {
  const error = Object.assign(new Error("render"), { digest: "1234567890" })
  const blob = await capture(error)
  expect(blob).toContain(`"digest":"1234567890"`)
  const shown = blob.match(/"support_reference":"(support_[^"]+)"/)?.[1] ?? ""
  expect(shown).toMatch(/^support_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/)
  expect(errorReference(error)).toBe(shown)
})

test("a message sent on its own and a string thrown are masked too", async () => {
  sent.length = 0
  Sentry.withScope((scope) => {
    contaminate(scope)
    Sentry.captureMessage(`${secrets.terminal} ${secrets.joinCode}`)
    Sentry.captureException(`${secrets.envValue} ${secrets.fileName}`)
  })
  await Sentry.flush(2000)
  expect(leaked(JSON.stringify(sent))).toEqual([])
})

test("stack frames keep the app path and drop the origin, query, host directory and source lines", () => {
  expect(scrubFile("https://console.example.test/_next/static/chunks/app-1a2b.js?v=secret#x")).toBe(
    "_next/static/chunks/app-1a2b.js",
  )
  expect(scrubFile("/home/user/paperboat/console/.next-a/server/chunks/ssr/x.js")).toBe(
    ".next-a/server/chunks/ssr/x.js",
  )
  expect(scrubFile("/home/user/private/dir/file.ts")).toBe("file.ts")
  expect(scrubText("see support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64 and request_7")).toBe(
    "see support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64 and request_7",
  )
})

test("the SDK sends errors and sampled traces only: no replay, breadcrumbs, user data, outgoing spans or trace headers", () => {
  const options = Sentry.getClient()!.getOptions()
  expect(options.tracesSampleRate).toBe(1)
  expect(options.tracePropagationTargets).toEqual([])
  expect(options.maxBreadcrumbs).toBe(0)
  const names = options.integrations.map((integration) => integration.name)
  for (const name of ["Replay", "Breadcrumbs", "HttpContext", "Feedback", "Http", "NodeFetch"]) expect(names).not.toContain(name)
})

test("the trace share is one value: unset is the default, a bad value turns traces off", () => {
  expect(parseRate(undefined, defaultTracesSampleRate)).toBe(defaultTracesSampleRate)
  expect(parseRate(" ", 0.5)).toBe(0.5)
  expect(parseRate("0.25", 0.5)).toBe(0.25)
  for (const bad of ["abc", "-1", "1.5", "NaN"]) expect(parseRate(bad, 0.5)).toBe(0)
  expect(buildSentryOptions("https://k@h.example.test/1", "r").tracesSampleRate).toBeUndefined()
})

test("without a DSN the SDK is off", () => {
  const off = buildSentryOptions(undefined, "")
  expect([off.dsn, off.enabled, off.release]).toEqual([undefined, false, undefined])
})

test("a control-plane outage event keeps its site tag, errno name and fixed sentence, and nothing of the network error", async () => {
  const sentTags = { site: "relay-csrf", cause_code: "ECONNREFUSED", host: secrets.url }
  sent.length = 0
  Sentry.withScope((scope) => {
    for (const [key, value] of Object.entries(sentTags)) scope.setTag(key, value)
    Sentry.captureException(new UpstreamUnavailable("relay-csrf"))
  })
  await Sentry.flush(2000)
  const blob = JSON.stringify(sent)
  expect(blob).toContain("An upstream did not answer (relay-csrf).")
  expect(blob).toContain('"site":"relay-csrf"')
  expect(blob).toContain('"cause_code":"ECONNREFUSED"')
  expect(leaked(blob)).toEqual([])
})

test("a Node system error keeps its type but not its text, which names hosts and addresses", async () => {
  const error = Object.assign(new Error("connect ECONNREFUSED 10.0.0.7:8080 for db.internal.example.test"), { code: "ECONNREFUSED" })
  const blob = await capture(error)
  expect(blob).not.toContain("10.0.0.7")
  expect(blob).not.toContain("db.internal")
})

test("a transaction keeps its route pattern, ids and timings and nothing of the URLs, queries or span data", async () => {
  sent.length = 0
  Sentry.startSpan(
    { name: "GET /machines/[id]?code=JOINCODE9X", op: "http.server", attributes: { "sentry.source": "route", "http.url": secrets.url, token: secrets.token } },
    () => {
      Sentry.startSpan({ name: `fetch ${secrets.url}`, op: "http.client", attributes: { "http.url": secrets.url, email: secrets.email } }, () => {})
    },
  )
  await Sentry.flush(2000)
  const blob = JSON.stringify(sent)
  expect(blob).toContain('"transaction":"GET /machines/[id]"')
  expect(blob).toContain('"op":"http.client"')
  expect(leaked(blob)).toEqual([])
  expect(blob).not.toContain("JOINCODE9X")
  expect(blob).not.toContain("fetch https")
})

test("route names: patterns stay, ids and URL-derived names do not", async () => {
  const { routeName } = await import("@/lib/sentry-mask")
  expect(routeName("GET /api/v1/[...path]")).toBe("GET /api/v1/[...path]")
  expect(routeName("/teams/:team/machines/term_abc123")).toBe("/teams/:team/machines/[id]")
  expect(routeName("/terminals/Secret-Name?code=x", "url")).toBe("[unparameterized url]")
})
