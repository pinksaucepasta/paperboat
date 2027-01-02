import { expect, mock, test } from "bun:test"
import { renderToReadableStream } from "react-dom/server"

mock.module("server-only", () => ({}))
const nextHeaders = await import("next/headers") // mock.module is process-wide: keep every export the other test files use
mock.module("next/headers", () => ({ ...nextHeaders, cookies: async () => ({ has: () => false, toString: () => "" }) }))
process.env.PAPERBOAT_SERVER_URL = "http://control.example.test"
const { default: SignInFailedPage } = await import("@/app/auth/failed/page")

const reference = "support_0b7c3a52-9d1e-4c8a-8f2b-3e5d7a9c1b64"
const html = async (search: { reason?: string; ref?: string }) => {
  const stream = await renderToReadableStream(<SignInFailedPage searchParams={Promise.resolve(search)} />)
  await stream.allReady
  return new Response(stream).text()
}

test("the failed page shows only a real support reference, never text a link put in the address", async () => {
  expect(await html({ ref: reference })).toContain(reference)
  expect(await html({ reason: "account_banned", ref: reference })).toContain(reference)
  const forged = await html({ ref: "contact-admin.example" })
  expect(forged).not.toContain("contact-admin.example")
  expect(forged).not.toContain("<code")
})

test("a failed sign-in also offers the company's, a refused account does not", async () => {
  expect(await html({})).toContain('href="/login/team"')
  expect(await html({ reason: "account_banned" })).not.toContain("/login/team")
})

test("a refusal asks to quote the reference only when a real one is shown", async () => {
  for (const reason of ["account_banned", "ip_blocked"]) {
    expect(await html({ reason, ref: reference })).toContain("Quote the reference below")
    for (const ref of [undefined, "support_abc-123"])
      expect(await html({ reason, ref })).not.toMatch(/quote the reference/i)
  }
})
