import { afterEach, beforeEach, expect, test } from "bun:test"
import { signInSessionsQuery } from "@/lib/accounts"
import { edgesQuery, relaysQuery, usageQuery } from "@/lib/api"
import { sampleFor } from "@/lib/api-sample"
import { transfersQuery, waitingRequestsQuery } from "@/lib/files"
import { mcpClientsQuery } from "@/lib/mcp-agents"
import { scopeOf, serversQuery } from "@/lib/network"
import { recipesPageQuery, recipesQuery } from "@/lib/recipes"
import { myInvitationsQuery, teamInvitationsQuery } from "@/lib/teams"
import { workspaceDomainsQuery } from "@/lib/workspace-domains"

/** Past every size a list used to stop at (50, 100, 200, 500). */
const count = 501

const lists: [RegExp, Parameters<typeof sampleFor>[0], "cursor"?][] = [
  [/\/teams\/[^/]+\/invitations$/, "GET /v1/teams/{team_id}/invitations"],
  [/\/team-invitations$/, "GET /v1/team-invitations"],
  [/\/team-inbox\/requests$/, "GET /v1/team-inbox/requests"],
  [/\/usage$/, "GET /v1/usage"],
  [/\/edges$/, "GET /v1/edges", "cursor"],
  [/\/relays$/, "GET /v1/relays", "cursor"],
  [/\/domains$/, "GET /v1/domains"],
  [/\/recipes$/, "GET /v1/workspaces/{ws}/recipes"],
  [/\/selfhost\/servers$/, "GET /v1/selfhost/servers"],
  [/\/mcp-clients$/, "GET /v1/mcp-clients"],
  [/\/auth\/sessions$/, "GET /v1/auth/sessions"],
]

const realFetch = globalThis.fetch
beforeEach(() => {
  globalThis.fetch = (async (input: string) => {
    const url = new URL(input, "http://console.test")
    const [, route, by] = lists.find(([path]) => path.test(url.pathname))!
    const base = sampleFor(route) as { items: object[] }
    const limit = Math.min(Number(url.searchParams.get("limit") ?? 50), 200)
    const from = Number(url.searchParams.get("offset") ?? url.searchParams.get("cursor") ?? 0)
    const items = Array.from({ length: Math.max(0, Math.min(limit, count - from)) }, () => base.items[0])
    const next = from + limit < count ? from + limit : null
    const position =
      by === "cursor"
        ? { next_cursor: next === null ? "" : String(next) }
        : { pagination: { limit, offset: from, total: count, next_offset: next } }
    return Response.json({ data: { ...base, items, total: count, ...position } })
  }) as unknown as typeof fetch
})
afterEach(() => {
  globalThis.fetch = realFetch
})

const read = <T>(query: { queryFn?: unknown }) =>
  (query.queryFn as (context: { signal: AbortSignal }) => Promise<T>)({ signal: new AbortController().signal })

test("a list shown or chosen from whole holds every row", async () => {
  const whole = [
    teamInvitationsQuery("acme"),
    myInvitationsQuery,
    waitingRequestsQuery("personal"),
    transfersQuery("personal"),
    edgesQuery,
    relaysQuery,
    workspaceDomainsQuery("personal"),
    recipesQuery("personal"),
    serversQuery(scopeOf(undefined)),
  ]
  for (const query of whole) expect((await read<unknown[]>(query)).length).toBe(count)
  expect((await read<{ items: unknown[] }>(usageQuery("personal", "7d"))).items.length).toBe(count)
})

test("a list with page numbers reaches its last row, also from past the end", async () => {
  const lastSessions = await read<{ items: unknown[]; total: number; page: number }>(signInSessionsQuery(99))
  expect([lastSessions.page, lastSessions.items.length, lastSessions.total]).toEqual([51, 1, count])
  for (const page of [mcpClientsQuery, (at: number) => recipesPageQuery("personal", at)]) {
    const last = await read<{ items: unknown[]; total: number; page: number }>(page(99))
    expect([last.page, last.items.length, last.total]).toEqual([11, 1, count])
  }
})
