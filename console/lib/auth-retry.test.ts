import { describe, expect, test } from "bun:test"
import { callbackRetry, callbackRetryPage, maxCallbackRetries } from "./auth-retry"

describe("callbackRetry (G-02)", () => {
  test("retries the same code and state with growing waits", () => {
    const first = callbackRetry(new URL("https://c.test/auth/callback?code=a&state=b&x=1"), "3")
    expect(first?.location).toBe("/auth/callback?code=a&state=b&attempt=1")
    expect(first?.delaySeconds).toBeGreaterThanOrEqual(3)
    const later = callbackRetry(new URL("https://c.test/auth/callback?code=a&state=b&attempt=4"), null)
    expect(later?.delaySeconds).toBeGreaterThanOrEqual(16)
    expect(later?.location).toContain("attempt=5")
  })
  test("gives up after the last attempt", () => {
    expect(
      callbackRetry(new URL(`https://c.test/auth/callback?code=a&state=b&attempt=${maxCallbackRetries}`), "1"),
    ).toBeUndefined()
  })
  test("the page refreshes to the escaped address", () => {
    const page = callbackRetryPage('/auth/callback?code=a"b&attempt=1', 4)
    expect(page).toContain('content="4;url=/auth/callback?code=a&quot;b&amp;attempt=1"')
  })
})
