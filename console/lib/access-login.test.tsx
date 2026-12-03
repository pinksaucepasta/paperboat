import { afterEach, expect, test } from "bun:test"
import { renderToStaticMarkup } from "react-dom/server"
import { AccessLoginFallback, issueHandoff } from "@/components/access-login/access-login"
import { ApiError } from "@/lib/api"

const realFetch = globalThis.fetch
afterEach(() => (globalThis.fetch = realFetch))

test("an unanswered handoff request fails as a timeout instead of leaving the spinner up for good", async () => {
  // A server that never answers: the request ends only when its signal aborts.
  globalThis.fetch = ((_input: unknown, init?: RequestInit) =>
    new Promise((_, reject) => init?.signal?.addEventListener("abort", () => reject(init.signal?.reason)))) as typeof fetch
  const started = Date.now()
  const error = await issueHandoff("t", 30).catch((e: unknown) => e)
  expect(error).toBeInstanceOf(ApiError)
  expect((error as ApiError).code).toBe("timeout")
  expect(Date.now() - started).toBeLessThan(1000)
})

test("the page's HTML is the brand screen with a spinner, not a blank page, until its script runs", () => {
  const html = renderToStaticMarkup(<AccessLoginFallback />)
  expect(html).toContain("brand-bar")
  expect(html).toContain("animate-spin")
})
