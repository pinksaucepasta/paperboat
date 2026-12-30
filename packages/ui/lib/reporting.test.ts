import { afterEach, expect, spyOn, test } from "bun:test"

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})
const answer = (body: unknown) => (async () => Response.json(body)) as unknown as typeof fetch

test("nothing is known while the server cannot be asked, and it is asked again", async () => {
  // Its own copy: the module keeps the first answer it got.
  const { serverReporting } = (await import(`${import.meta.dir}/reporting.ts?down`)) as typeof import("@/lib/reporting")
  globalThis.fetch = answer({ error: {} })
  expect(await serverReporting()).toBeNull()
  globalThis.fetch = answer({ data: { features: ["own_accounts"] } })
  expect(await serverReporting()).toEqual({ features: ["own_accounts"] })
})

test("an open tab follows a changed PostHog within five minutes", async () => {
  const { serverReporting } = (await import(
    `${import.meta.dir}/reporting.ts?changed`
  )) as typeof import("@/lib/reporting")
  const at = Date.now()
  const now = spyOn(Date, "now").mockReturnValue(at)
  try {
    globalThis.fetch = answer({ data: { features: ["own_accounts"] } })
    await serverReporting()
    const changed = { features: [], usage_statistics: { host: "https://eu.example.test", key: "phc_2" } }
    globalThis.fetch = answer({ data: changed })
    expect(await serverReporting()).toEqual({ features: ["own_accounts"] })
    now.mockReturnValue(at + 6 * 60_000)
    expect(await serverReporting()).toEqual(changed)
  } finally {
    now.mockRestore()
  }
})
