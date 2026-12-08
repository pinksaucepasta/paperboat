import { expect, mock, test } from "bun:test"

const captured: unknown[] = []
mock.module("@sentry/core", () => ({ captureException: (error: unknown) => captured.push(error) }))

const { reportShownError } = await import("@/lib/sentry-report")
const { ApiError } = await import("@/lib/api")

// GlitchTip CONSOLE-15: an unavailable control plane is shown as "temporarily unavailable"; it is not a browser fault.
test("an unreachable or overloaded control plane is not reported", () => {
  captured.length = 0
  for (const status of [0, 502, 503, 504]) reportShownError(new ApiError(status, "unavailable", "Paperboat is temporarily unavailable."))
  expect(captured).toHaveLength(0)
})

test("a 500 and a page bug are still reported", () => {
  captured.length = 0
  reportShownError(new ApiError(500, "internal", "Something went wrong."))
  reportShownError(new TypeError("x is undefined"))
  expect(captured).toHaveLength(2)
})
