import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test"

import { QueryClient, QueryObserver } from "@tanstack/react-query"
import { sampleFor } from "@/lib/api-sample"
import { connectingPoll, tunnelPoll, tunnelQuery, type Tunnel } from "@/lib/tunnels"

type Body = { state: string; endpoint_state?: string; deadline?: string }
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
let expiresAt: string | undefined
let polls = 0

beforeEach(() => {
  polls = 0
  expiresAt = undefined
  jest.useFakeTimers()
  jest.setSystemTime(new Date("2026-11-18T11:59:00Z"))
  globalThis.fetch = (async () => {
    polls++
    return Response.json({
      data: {
        ...(sampleFor("GET /v1/tunnels/{tunnel_id}") as object),
        address_change: undefined,
        ...(expiresAt && { expires_at: expiresAt }),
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
    ["owner_disconnected", { state: "owner_disconnected" }],
    ["ended endpoint_state", { state: "connecting", endpoint_state: "ended" }],
    ["past deadline", { state: "connecting", deadline: "2026-11-18T11:58:00Z" }],
  ] as const) {
    test(`no poll after ${name}`, async () => {
      expect((await pollsAfterFirstAnswer(answer, false)).after).toBe(0)
    })
  }

  test("no poll past expires_at", async () => {
    expiresAt = "2026-11-18T11:58:00Z"
    expect((await pollsAfterFirstAnswer({ state: "connecting" }, true)).after).toBe(0)
  })

  test("origin_unavailable keeps polling every 3 s while waiting for ready", async () => {
    const { first, after } = await pollsAfterFirstAnswer({ state: "origin_unavailable" }, true)
    expect(first).toBe(1)
    expect(after).toBeGreaterThanOrEqual(3)
    expect(after).toBeLessThanOrEqual(4)
  })

  test("no poll after ready when waiting for ready", async () => {
    expect((await pollsAfterFirstAnswer({ state: "ready" }, true)).after).toBe(0)
  })

  test("a ready tunnel keeps polling for the inspector", async () => {
    expect((await pollsAfterFirstAnswer({ state: "ready" }, false)).after).toBeGreaterThan(0)
  })
})

describe("connectingPoll", () => {
  const tunnel = (summary_code: string) => ({ summary_code }) as Tunnel

  test("polls fast while connecting, slower while waiting or live, and stops once ended", () => {
    expect(connectingPoll(undefined)).toBe(1_000)
    for (const code of ["pending", "route_unavailable", "address_pending", "connecting"])
      expect(connectingPoll(tunnel(code))).toBe(1_000)
    for (const code of ["origin_unreachable", "origin_unavailable"]) expect(connectingPoll(tunnel(code))).toBe(3_000)
    for (const code of ["ready", "region_down"]) expect(connectingPoll(tunnel(code))).toBe(10_000)
    for (const code of ["stopped", "expired", "tunnel_expired", "owner_disconnected", "custom_domain_required"])
      expect(connectingPoll(tunnel(code))).toBe(false)
  })
})
