import { expect, spyOn, test } from "bun:test"
import type { Envelope } from "@sentry/core"

const Sentry = await import("@sentry/browser")
const { buildSentryOptions, defaultLimits } = await import("@/lib/sentry-options")
const { logFailureLine } = await import("@/lib/log-line")

const reference = "support_01234567-89ab-4def-8123-456789abcdef"

test("a line leaves with its fixed words and allowed fields only, and a flood is bounded", async () => {
  const sent: string[] = []
  Sentry.init({
    ...buildSentryOptions("https://publickey@sentry.example.test/1", "a1b2", 0),
    transport: () => ({
      send: async (envelope: Envelope) => {
        for (const [header, items] of envelope[1]) if (header.type === "log") sent.push(JSON.stringify(items))
        return {}
      },
      flush: async () => true,
    }),
  })
  const journal = spyOn(console, "error").mockImplementation(() => {})
  Sentry.getCurrentScope().setUser({ id: "user_secret", email: "zoe@example.test" })
  logFailureLine("console api failure", {
    support_reference: reference,
    request_id: "request_secret",
    status: 503,
    method: "GET",
    route: "machines/:id",
    cause: "TypeError: https://zoe.example.test/secret 203.0.113.9",
  })
  Sentry.logger.error("anything secret else")
  for (let i = 0; i < 500; i++) logFailureLine("console prefetch failure", { path: "machines", status: 500 })
  await Sentry.flush(5000)
  journal.mockRestore()
  const text = sent.join("\n")
  for (const want of [`console api failure ${reference}`, "machines/:id", "503", "a1b2"]) expect(text).toContain(want)
  for (const secret of ["secret", "zoe", "203.0.113.9", "sentry.sdk"]) expect(text).not.toContain(secret)
  expect(text.split('"body"').length - 1).toBe(defaultLimits.logsPerMinute)
  await Sentry.close()
})
