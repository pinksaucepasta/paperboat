import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test"

import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { sampleFor } from "@/lib/api-sample"
import { tunnelPoll, tunnelQuery } from "@/lib/tunnels"

type Body = { state: string }
const lease = {
  owner_session_id: "s",
  owner_session_kind: "foreground",
  deadline: "2026-11-18T12:00:00Z",
  last_renewed_at: "2026-11-18T12:00:00Z",
  endpoint_state: "ready",
  route_id: "r",
}
const realFetch = globalThis.fetch
let body: Body
let polls = 0

beforeEach(() => {
  polls = 0
  jest.useFakeTimers()
  globalThis.fetch = (async () => {
    polls++
    return Response.json({
      data: {
        ...(sampleFor("GET /v1/tunnels/{tunnel_id}") as object),
        address_change: undefined,
        lease: { ...lease, ...body },
      },
    })
  }) as unknown as typeof fetch
})
afterEach(() => {
  jest.useRealTimers()
  globalThis.fetch = realFetch
})

async function advance(ms: number) {
  for (let t = 0; t < ms; t += 100) {
    jest.advanceTimersByTime(100)
    for (let i = 0; i < 20; i++) await Promise.resolve()
  }
}

/** Polls made in the 10 s after the first answer, for a temporary tunnel that answers `answer` every time. */
async function pollsAfterFirstAnswer(answer: Body, untilReady: boolean) {
  body = answer
  const observer = new QueryObserver(new QueryClient(), {
    ...tunnelQuery("p1"),
    refetchInterval: tunnelPoll(1_000, untilReady),
  })
  const stop = observer.subscribe(() => {})
  await advance(100)
  const first = polls
  await advance(10_000)
  stop()
  return { first, after: polls - first }
}

describe("tunnelPoll", () => {
  test("a starting tunnel keeps polling", async () => {
    const { first, after } = await pollsAfterFirstAnswer({ state: "connecting" }, true)
    expect(first).toBe(1)
    expect(after).toBeGreaterThanOrEqual(9)
  })

  for (const [name, answer] of [
    ["expired", { state: "expired" }],
    ["stopped", { state: "stopped" }],
  ] as const) {
    test(`no poll after ${name}`, async () => {
      expect((await pollsAfterFirstAnswer(answer, false)).after).toBe(0)
    })
  }

  test("no poll after ready when waiting for ready", async () => {
    expect((await pollsAfterFirstAnswer({ state: "ready" }, true)).after).toBe(0)
  })

  test("a ready tunnel keeps polling for the inspector", async () => {
    expect((await pollsAfterFirstAnswer({ state: "ready" }, false)).after).toBeGreaterThan(0)
  })
})
