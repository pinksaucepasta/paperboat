import { describe, expect, test } from "bun:test"
import { isDocumentNavigation } from "./auth-gate"

describe("isDocumentNavigation (G-02)", () => {
  test("a page load starts sign-in", () => {
    expect(
      isDocumentNavigation("GET", new Headers({ "sec-fetch-mode": "navigate", "sec-fetch-dest": "document" })),
    ).toBe(true)
    expect(isDocumentNavigation("GET", new Headers())).toBe(true)
  })
  test("RSC, prefetch, server actions and fetches never do", () => {
    const cases: Record<string, string>[] = [
      { rsc: "1" },
      { "next-router-prefetch": "1" },
      { purpose: "prefetch" },
      { "sec-purpose": "prefetch;prerender" },
      { "sec-fetch-mode": "cors" },
      { "sec-fetch-dest": "empty" },
    ]
    for (const h of cases) {
      expect(isDocumentNavigation("GET", new Headers(h))).toBe(false)
    }
    expect(isDocumentNavigation("POST", new Headers({ "next-action": "abc" }))).toBe(false)
  })
})
