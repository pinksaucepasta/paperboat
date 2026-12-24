import { expect, test } from "bun:test"
import { ApiError } from "@/lib/api-error"
import { reportsShownError } from "@/lib/sentry-report"

// GlitchTip CONSOLE-15: an unavailable control plane is shown as "temporarily unavailable"; it is not a browser fault.
test("an unreachable or overloaded control plane is not reported", () => {
  for (const status of [0, 502, 503, 504]) {
    expect(reportsShownError(new ApiError(status, "unavailable", "Paperboat is temporarily unavailable."))).toBe(false)
  }
  expect(reportsShownError(new ApiError(404, "not_found", "Not found."))).toBe(false)
})

test("a 500 and a page bug are still reported", () => {
  expect(reportsShownError(new ApiError(500, "internal", "Something went wrong."))).toBe(true)
  expect(reportsShownError(new TypeError("x is undefined"))).toBe(true)
})
