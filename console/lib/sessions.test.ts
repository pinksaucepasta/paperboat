import { afterEach, beforeEach, expect, test } from "bun:test"
import { signInSessionsPageSize, signInSessionsQuery, type SignInSession } from "@/lib/accounts"
import type { CliSession } from "@/lib/cli-sessions"
import { groupCliSessions, signInSessionRow } from "@/lib/session-rows"

const cli = (id: string, over: Partial<CliSession> = {}): CliSession => ({
  cli_client_session_id: id,
  client_id: "paperboat",
  client_label: "Pixel 9",
  device_type: "app",
  os: "android",
  scopes: ["machines:connect"],
  state: "active",
  created_at: "2026-12-01T00:00:00Z",
  last_used_at: "2026-12-02T00:00:00Z",
  approved_at: "2026-12-01T00:00:00Z",
  revoked_at: null,
  revocation_reason: null,
  current: false,
  machine_id: null,
  ...over,
})

const signIn = (id: string, over: Partial<SignInSession> = {}): SignInSession => ({
  session_id: id,
  current: false,
  client: "Chrome on Linux",
  address: "198.51.100.9",
  created_at: "2026-12-01T00:00:00Z",
  last_seen_at: "2026-12-20T00:00:00Z",
  expires_at: "2027-01-20T00:00:00Z",
  count: 1,
  ...over,
})

test("groupCliSessions merges identical sessions, keeps the newest timestamp and all ids, and keeps order", () => {
  const rows = groupCliSessions([
    cli("c1", { last_used_at: "2026-12-20T12:00:00Z" }),
    cli("c2", { client_label: "box-1", device_type: "desktop", os: "linux", machine_id: "m1" }),
    cli("c3", { last_used_at: "2026-12-22T08:00:00Z" }),
    cli("c4", { last_used_at: "2026-12-19T00:00:00Z" }),
  ])
  expect(rows).toHaveLength(2)
  expect(rows[0]).toEqual({
    key: "Pixel 9\nPaperboat app · Android\n",
    label: "Pixel 9",
    detail: "Paperboat app · Android",
    lastUsed: "2026-12-22T08:00:00Z",
    timeVerb: "used",
    count: 3,
    ids: ["c1", "c3", "c4"],
  })
  expect(rows[1].href).toBe("/machines/m1")
  expect(rows[1].count).toBe(1)
})

test("signInSessionRow maps current, grouped count, newest IP, unknown browser, and missing last_seen_at", () => {
  expect(signInSessionRow(signIn("s1", { current: true, count: 1, address: "203.0.113.1" }))).toEqual({
    key: "s1",
    label: "Chrome on Linux",
    detail: "203.0.113.1",
    lastUsed: "2026-12-20T00:00:00Z",
    timeVerb: "used",
    current: true,
    count: 1,
    ids: ["s1"],
  })
  expect(signInSessionRow(signIn("s2", { client: "", count: 9, last_seen_at: undefined, address: undefined }))).toEqual(
    {
      key: "s2",
      label: "Unknown browser",
      lastUsed: "2026-12-01T00:00:00Z",
      timeVerb: "since",
      current: false,
      count: 9,
      ids: ["s2"],
    },
  )
})

const realFetch = globalThis.fetch
beforeEach(() => {
  const dataset: SignInSession[] = [
    signIn("cur", { current: true, count: 1, address: "203.0.113.1", last_seen_at: "2026-12-10T00:00:00Z" }),
    signIn("chrome-9", { count: 9, address: "198.51.100.9", last_seen_at: "2026-12-29T00:00:00Z" }),
    ...Array.from({ length: 10 }, (_, i) =>
      signIn(`ff-${i + 1}`, {
        client: `Firefox ${i + 1} on macOS`,
        address: `203.0.113.${i + 10}`,
        last_seen_at: `2026-12-${String(28 - i).padStart(2, "0")}T00:00:00Z`,
      }),
    ),
  ]
  globalThis.fetch = (async (input: string) => {
    const url = new URL(input, "http://console.test")
    const limit = Number(url.searchParams.get("limit"))
    const offset = Number(url.searchParams.get("offset"))
    const items = dataset.slice(offset, offset + limit)
    const next = offset + limit < dataset.length ? offset + limit : null
    return Response.json({
      data: {
        items,
        total: dataset.length,
        pagination: { limit, offset, total: dataset.length, next_offset: next },
      },
    })
  }) as unknown as typeof fetch
})
afterEach(() => {
  globalThis.fetch = realFetch
})

test("signInSessionsQuery pages at 10 rows without losing or doubling any row", async () => {
  expect(signInSessionsPageSize).toBe(10)
  const read = (page: number) =>
    (
      signInSessionsQuery(page).queryFn as (ctx: {
        signal: AbortSignal
      }) => Promise<{ items: SignInSession[]; total: number; page: number }>
    )({ signal: new AbortController().signal })
  const page1 = await read(1)
  const page2 = await read(2)
  expect([page1.items.length, page1.total, page1.items[0].session_id, page1.items[1].count]).toEqual([10, 12, "cur", 9])
  expect([page2.items.length, page2.total]).toEqual([2, 12])
  const ids = [...page1.items, ...page2.items].map((item) => item.session_id)
  expect(new Set(ids).size).toBe(12)
  const clamped = await read(5)
  expect([clamped.page, clamped.items.length]).toEqual([2, 2])
})
