import { expect, test } from "bun:test"
import { ApiError } from "@/lib/api-error"
import { answered, bounded, idempotencyKey, readAnswer, refusal, retryAfterMs } from "@/lib/request"

const reference = "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64"
const words = { timeout: "Too long.", network: "Not reached." }
const failing = (error: unknown) => answered(words, () => Promise.reject(error)).catch((e: unknown) => e)

test("no answer is said in the app's words; a cancelled request stays cancelled", async () => {
  expect(await failing(new TypeError("Failed to fetch"))).toMatchObject({
    status: 0,
    code: "network",
    message: "Not reached.",
  })
  expect(await failing(new DOMException("", "TimeoutError"))).toMatchObject({ code: "timeout", message: "Too long." })
  const cancelled = new DOMException("", "AbortError")
  expect(await failing(cancelled)).toBe(cancelled)
  const own = new ApiError(503, "maintenance", "m")
  expect(await failing(own)).toBe(own)
})

test("only reads have a deadline", () => {
  expect(bounded().signal).toBeInstanceOf(AbortSignal)
  expect(bounded({ method: "GET" }).signal).toBeInstanceOf(AbortSignal)
  expect(bounded({ method: "POST" }).signal).toBeUndefined()
})

test("a refusal carries everything the server said, or the app's words when it said nothing", async () => {
  const otherwise = { code: "unavailable", message: "Unavailable." }
  const said = Response.json(
    { error: { code: "x", message: "Theirs.", details: { a: 1 }, support_reference: reference } },
    { status: 429, headers: { "retry-after": "3" } },
  )
  const body = await readAnswer(said)
  expect(refusal(said, body?.error, otherwise)).toMatchObject({
    status: 429,
    code: "x",
    message: "Theirs.",
    details: { a: 1 },
    retryAfterMs: 3000,
    reference,
  })
  expect(refusal(said, body?.error, otherwise, { x: "Ours." }).message).toBe("Ours.")

  const html = new Response("<html>", { status: 502, headers: { "support-reference": reference } })
  expect(await readAnswer(html)).toBeNull()
  expect(refusal(html, undefined, otherwise)).toMatchObject({ status: 502, ...otherwise, reference })
})

test("Retry-After is read as seconds or a date, and bounded", () => {
  const at = (value: string) => new Response(null, { headers: { "retry-after": value } })
  expect(retryAfterMs(at("3"))).toBe(3000)
  expect(retryAfterMs(at("99999"))).toBe(600_000)
  expect(retryAfterMs(new Response(null), 0)).toBeUndefined()
  expect(retryAfterMs(at(new Date(5000).toUTCString()), 2000)).toBe(3000)
})

test("a request key needs no HTTPS page", () => {
  const real = crypto.randomUUID
  Object.assign(crypto, { randomUUID: undefined })
  try {
    expect(idempotencyKey()).toMatch(/^[0-9a-f]{32}$/)
    expect(idempotencyKey()).not.toBe(idempotencyKey())
  } finally {
    Object.assign(crypto, { randomUUID: real })
  }
})
