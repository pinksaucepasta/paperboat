import { afterAll, beforeAll, expect, test } from "bun:test"
import type { Envelope } from "@sentry/core"

// The SDK-level flood guard (sentry-options.ts `budget`, wired into beforeSend and beforeSendTransaction): whatever loops or breaks,
// a process sends at most the per-minute budget of events and of transactions. The route-level streaks are in outage-report.test.ts.
process.env.NEXT_PUBLIC_SENTRY_DSN = "https://publickey@sentry.example.test/1"
const Sentry = await import("@sentry/browser")
const { budget, buildSentryOptions, defaultLimits } = await import("@/lib/sentry-options")

const counts = { event: 0, transaction: 0 }
beforeAll(() => {
  Sentry.init({
    ...buildSentryOptions(process.env.NEXT_PUBLIC_SENTRY_DSN, "flood", 1),
    transport: () => ({
      send: async (envelope: Envelope) => {
        for (const [header] of envelope[1]) if (header.type === "event" || header.type === "transaction") counts[header.type]++
        return {}
      },
      flush: async () => true,
    }),
  })
})
afterAll(async () => {
  await Sentry.close()
})

test("a loop of 2000 different errors sends at most the per-minute event budget", async () => {
  for (let i = 0; i < 2000; i++) Sentry.captureException(new Error(`broken ${i}`))
  await Sentry.flush(5000)
  expect(counts.event).toBe(defaultLimits.eventsPerMinute)
})

test("a burst of 5000 sampled requests sends at most the per-minute transaction budget", async () => {
  for (let i = 0; i < 5000; i++) Sentry.startSpan({ name: "GET /machines", op: "http.server", attributes: { "sentry.source": "route" } }, () => {})
  await Sentry.flush(5000)
  expect(counts.transaction).toBe(defaultLimits.transactionsPerMinute)
})

test("the budget opens again in the next minute", () => {
  let t = 1_000
  const allow = budget(2, () => t)
  expect([allow(), allow(), allow(), allow()]).toEqual([true, true, false, false])
  t += 60_000
  expect(allow()).toBe(true)
})
