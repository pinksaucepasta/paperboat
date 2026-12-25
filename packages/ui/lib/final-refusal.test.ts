import { expect, test } from "bun:test"
import { ApiError, isFinalRefusal, worthRetrying } from "@/lib/api-error"

test("only a 403 is a refusal the page words itself; other statuses retry", () => {
  expect(isFinalRefusal(new ApiError(403, "sso_required", "x"))).toBe(true)
  expect(isFinalRefusal(new ApiError(409, "state_changed", "x"))).toBe(false)
  expect(isFinalRefusal(new ApiError(429, "rate_limited", "x"))).toBe(false)
  expect(isFinalRefusal(new Error("network"))).toBe(false)
})

test("a read is tried twice more, unless trying again cannot help", () => {
  const outage = new ApiError(503, "unavailable", "x")
  expect([0, 1, 2].map((failures) => worthRetrying(failures, outage))).toEqual([true, true, false])
  expect(worthRetrying(0, new Error("network"))).toBe(true)
  expect(worthRetrying(0, new ApiError(404, "not_found", "x"))).toBe(false)
  expect(worthRetrying(0, new ApiError(503, "money_not_configured", "x"))).toBe(false)
})
