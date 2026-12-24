import { afterEach, beforeEach, expect, test } from "bun:test"

const { api, apiAction, resetSigningInForTests } = await import("@/lib/api")
const { askNow, askOnReturn, maintenance } = await import("@/lib/maintenance")
const { sampleFor } = await import("@/lib/api-sample")

const realFetch = globalThis.fetch
const realWindow = (globalThis as { window?: unknown }).window
const refusal = (retryAfter = "60") =>
  Response.json(
    {
      error: {
        code: "maintenance",
        message: "x",
        request_id: "r",
        details: { text: "Moving the database.", expected_end: "2026-12-24T09:00:00Z" },
      },
    },
    { status: 503, headers: { "retry-after": retryAfter } },
  )
let answer: () => Response | Promise<Response>
let asked: string[]
let assigned: string[]

beforeEach(() => {
  asked = []
  assigned = []
  ;(globalThis as { window?: unknown }).window = {
    location: { pathname: "/", search: "", assign: (url: string) => assigned.push(url) },
  }
  answer = () => refusal()
  globalThis.fetch = (async (input: string) => {
    asked.push(String(input).replace("/api/v1/", ""))
    const now = await answer()
    return now.ok ? Response.json({ data: sampleFor("GET /v1/machines/overview", {}) }) : now
  }) as unknown as typeof fetch
})
afterEach(async () => {
  answer = () => new Response("{}")
  await askNow()
  resetSigningInForTests()
  globalThis.fetch = realFetch
  ;(globalThis as { window?: unknown }).window = realWindow
})
const settle = () => new Promise((resolve) => setTimeout(resolve, 20))

test("reads wait without asking again, and answer when it is over; nobody is signed out", async () => {
  const first = api("machines/overview")
  await settle()
  expect(maintenance()).toEqual({ text: "Moving the database.", expectedEnd: "2026-12-24T09:00:00Z", retryMs: 60_000 })
  const second = api("machines/overview")
  await settle()
  expect(asked).toEqual(["machines/overview"])

  await Promise.all([askNow(), askNow()])
  expect(asked).toEqual(["machines/overview", "client-configuration"])
  expect(maintenance()).toBeDefined()

  answer = () => new Response("{}")
  await askNow()
  expect(maintenance()).toBeUndefined()
  expect(await Promise.all([first, second])).toHaveLength(2)
  expect(assigned).toEqual([])
})

test("one timer asks after Retry-After", async () => {
  answer = () => refusal("0.05")
  const read = api("machines/overview")
  await settle()
  answer = () => new Response("{}")
  await read
  expect(asked).toEqual(["machines/overview", "client-configuration", "machines/overview"])
})

test("a change is refused, not repeated, and not sent at all while it is on", async () => {
  const change = () => apiAction("machines/m/restart", { method: "POST" })
  await expect(change()).rejects.toMatchObject({ code: "maintenance", status: 503 })
  await expect(change()).rejects.toMatchObject({ code: "maintenance" })
  expect(asked).toEqual(["machines/m/restart"])
})

test("a waiting read ends when its page goes away", async () => {
  const left = new AbortController()
  const read = api("machines/overview", { signal: left.signal })
  await settle()
  left.abort()
  await expect(read).rejects.toMatchObject({ name: "AbortError" })
})

test("a silent or failing server does not end it, and an ordinary 503 does not start it", async () => {
  answer = () => Response.json({ error: { code: "unavailable", message: "x" } }, { status: 503 })
  await expect(api("machines/overview")).rejects.toMatchObject({ code: "unavailable" })
  expect(maintenance()).toBeUndefined()

  answer = () => refusal()
  await expect(apiAction("a", { method: "POST" })).rejects.toThrow()
  answer = () => new Response("bad gateway", { status: 502 })
  await askNow()
  expect(maintenance()).toBeDefined()
  answer = () => Promise.reject(new TypeError("Failed to fetch"))
  await askNow()
  expect(maintenance()).toBeDefined()
})

test("only a 200 says it is over", async () => {
  await expect(apiAction("a", { method: "POST" })).rejects.toThrow()
  for (const status of [403, 404, 429]) {
    answer = () => new Response("{}", { status })
    await askNow()
    expect(maintenance()).toBeDefined()
  }
})

test("coming back to the tab asks at most once in 5 seconds", async () => {
  await expect(apiAction("a", { method: "POST" })).rejects.toThrow()
  asked = []
  for (let i = 0; i < 3; i++) {
    askOnReturn()
    await settle()
  }
  expect(asked).toEqual(["client-configuration"])
})
