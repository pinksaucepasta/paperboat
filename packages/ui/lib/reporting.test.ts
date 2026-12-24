import { afterEach, expect, test } from "bun:test"

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})
const answer = (body: unknown) => (async () => Response.json(body)) as unknown as typeof fetch
// Each its own copy: the module keeps the first answer it got.
const load = async (name: string) => (await import(`${import.meta.dir}/reporting.ts?${name}`)) as typeof import("@/lib/reporting")

test("only the hosted service reports to us", async () => {
  globalThis.fetch = answer({ data: { features: ["billing"] } })
  expect(await (await load("hosted")).reportsToUs()).toBe(true)
  globalThis.fetch = answer({ data: { features: ["own_accounts"] } })
  expect(await (await load("own")).reportsToUs()).toBe(false)
})

test("an error report of an installation that is somebody's own is dropped before it is sent", async () => {
  const { onlyFromOurs } = await import("@/lib/sentry-options")
  const event = { type: undefined, message: "probe" }
  const keep = (e: typeof event) => e
  expect(await onlyFromOurs({ beforeSend: keep }, async () => false).beforeSend!(event, {})).toBeNull()
  expect(await onlyFromOurs({ beforeSend: keep }, async () => true).beforeSend!(event, {})).toBe(event)
})

test("nothing is reported while the server cannot be asked, and it is asked again", async () => {
  const { reportsToUs } = await load("down")
  globalThis.fetch = answer({ error: {} })
  expect(await reportsToUs()).toBe(false)
  globalThis.fetch = answer({ data: { features: [] } })
  expect(await reportsToUs()).toBe(true)
})
