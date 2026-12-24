import { afterEach, expect, test } from "bun:test"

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
