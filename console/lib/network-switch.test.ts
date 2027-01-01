import { afterEach, expect, test } from "bun:test"
import { sampleFor } from "@/lib/api-sample"
import {
  changeServer,
  liveOf,
  previewEdgePair,
  saveEdgePair,
  savePool,
  scopeOf,
  switchEdgesStoppingLive,
  ufwLine,
  type LiveItem,
  type Server,
} from "@/lib/network"
import { ApiError } from "@/lib/api"
import { tunnelsWithOwnNames, type WorkspaceDomain } from "@/lib/workspace-domains"

const realFetch = globalThis.fetch
afterEach(() => {
  globalThis.fetch = realFetch
})

const region = (id: string) => ({ id, name: id, status: "ready" })
const choice = { kind: "self_hosted" as const, primaryRegion: "r1", fallbackRegion: "r2" }
const json = (status: number, body: unknown, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), { status, headers: { "content-type": "application/json", ...headers } })
const tunnel = (desired: string) => ({
  schema: "paperboat.tunnel/v1",
  kind: "tunnel",
  id: "t1",
  account_id: "u",
  name: "n",
  desired_state: desired,
  access_mode: "public",
  etag: '"1"',
  generation: 1,
  stable_endpoint_id: "e",
  stable_endpoint: "https://t.example.test",
  created_by_host_id: "m",
  created_by_actor_id: "u",
  summary_code: "pending",
  created_at: "2026-11-18T12:00:00Z",
  updated_at: "2026-11-18T12:00:00Z",
})
const refusal = (items: unknown[], count = items.length) =>
  json(409, { error: { code: "tunnels_running", message: "m", details: { count, items } } })

test("a refusal names what runs; any other error does not", () => {
  const items = [{ id: "p1", name: "quiet-river", temporary: true }]
  const error = new ApiError(409, "tunnels_running", "m", { count: 1, items })
  expect(liveOf(error)).toEqual({ count: 1, items })
  expect(liveOf(new ApiError(409, "other", "m", { count: 1, items }))).toBeUndefined()
  expect(liveOf(new Error("x"))).toBeUndefined()
})

test("switching stops what the server names, each its own way, and asks again until it accepts", async () => {
  const calls: string[] = []
  const asked: string[][] = [
    [JSON.stringify({ id: "p1", name: "n", temporary: true }), JSON.stringify({ id: "t1", name: "n" })],
    [JSON.stringify({ id: "p2", name: "n", temporary: true })],
  ]
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(
      typeof input === "string" ? input : input instanceof URL ? input.href : input.url,
      "http://console.test",
    )
    const call = `${init?.method ?? "GET"} ${url.pathname.replace("/api/v1/", "")}`
    calls.push(call)
    if (call === "PUT edges/pair") {
      const next = asked.shift()
      return next
        ? refusal(
            next.map((item) => JSON.parse(item)),
            3,
          )
        : json(200, {
            data: {
              kind: "self_hosted",
              automatic: false,
              primary: region("r1"),
              fallback: region("r2"),
              new_addresses: [],
              need_domain: [],
            },
          })
    }
    if (call.startsWith("GET tunnels/")) return json(200, { data: tunnel("active") })
    if (call === "POST tunnels/t1/pause") return json(200, { data: tunnel("paused") })
    return json(200, { data: {} })
  }) as typeof fetch
  const stopped: LiveItem[] = []
  const pair = await switchEdgesStoppingLive("personal", choice, stopped)
  expect(pair.primary.id).toBe("r1")
  expect(stopped.map((item) => item.id)).toEqual(["p1", "t1", "p2"])
  expect(calls.filter((call) => call.startsWith("DELETE tunnels/")).sort()).toEqual([
    "DELETE tunnels/p1",
    "DELETE tunnels/p2",
  ])
  expect(calls).toContain("POST tunnels/t1/pause")
  expect(calls.filter((call) => call === "PUT edges/pair").length).toBe(3)
})

test("what stopped before a round failed is still said when the next try succeeds", async () => {
  const rounds = [
    () => refusal([{ id: "p1", name: "first", temporary: true }]),
    () =>
      refusal([
        { id: "p2", name: "second", temporary: true },
        { id: "p3", name: "stays", temporary: true },
      ]),
    () => refusal([{ id: "p3", name: "stays", temporary: true }]),
    () =>
      json(200, {
        data: { kind: "self_hosted", automatic: false, primary: region("r1"), new_addresses: [], need_domain: [] },
      }),
  ]
  let failing = true
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = new URL(input instanceof Request ? input.url : String(input), "http://console.test").pathname
    if (path.endsWith("/edges/pair")) return rounds.shift()!()
    if (path.endsWith("/p3") && init?.method === "DELETE" && failing) {
      failing = false
      return json(403, { error: { code: "forbidden", message: "m" } })
    }
    if (path.includes("/tunnels/") && (init?.method ?? "GET") === "GET") return json(200, { data: tunnel("active") })
    return json(200, { data: {} })
  }) as typeof fetch
  const stopped: LiveItem[] = []
  await expect(switchEdgesStoppingLive("personal", choice, stopped)).rejects.toMatchObject({ code: "forbidden" })
  expect(stopped.map((item) => item.name)).toEqual(["first", "second"])
  await switchEdgesStoppingLive("personal", choice, stopped)
  expect(stopped.map((item) => item.name)).toEqual(["first", "second", "stays"])
})

test("a refusal that names nothing stops nothing and is shown as it is", async () => {
  globalThis.fetch = (async () => refusal([], 2)) as unknown as typeof fetch
  await expect(switchEdgesStoppingLive("personal", choice, [])).rejects.toMatchObject({ code: "tunnels_running" })
})

test("the pair is saved as regions, and a node is changed by its own ID, in its workspace", async () => {
  const sent: string[] = []
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(
      typeof input === "string" ? input : input instanceof URL ? input.href : input.url,
      "http://console.test",
    )
    sent.push(`${init?.method} ${url.pathname.replace("/api/v1/", "")}${url.search} ${init?.body ?? ""}`)
    if (url.pathname.includes("selfhost/servers"))
      return json(200, { data: sampleFor("GET /v1/selfhost/servers/{serverID}") })
    return json(200, {
      data: {
        kind: "self_hosted",
        automatic: false,
        primary: region("r1"),
        fallback: region("r2"),
        new_addresses: [],
        need_domain: [],
      },
    })
  }) as typeof fetch
  await switchEdgesStoppingLive("personal", choice, [])
  await changeServer({ kind: "team", id: "acme" }, { server_id: "srv/1" } as Server, { tunnels: false })
  expect(sent).toEqual([
    'PUT edges/pair?workspace=personal {"kind":"self_hosted","primary_region":"r1","fallback_region":"r2"}',
    'PATCH selfhost/servers/srv%2F1?scope_kind=team&scope_id=acme {"tunnels":false}',
  ])
})

test("automatic edge pairs omit regions and relay pool changes send only the mode", async () => {
  const sent: string[] = []
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(
      typeof input === "string" ? input : input instanceof URL ? input.href : input.url,
      "http://console.test",
    )
    sent.push(`${init?.method} ${url.pathname.replace("/api/v1/", "")}${url.search} ${init?.body ?? ""}`)
    if (url.pathname.includes("selfhost/pools/")) return json(200, { data: { mode: "mixed", installation_ids: [] } })
    return json(200, {
      data: {
        kind: "managed",
        automatic: true,
        primary: region("r1"),
        fallback: region("r2"),
        new_addresses: [],
        need_domain: [],
      },
    })
  }) as typeof fetch
  await saveEdgePair("personal", { kind: "managed" })
  await saveEdgePair("personal", { kind: "self_hosted" })
  for (const mode of ["mixed", "self-hosted-only", "managed-only"] as const) {
    await savePool("relay", scopeOf(undefined), { mode })
  }
  expect(sent).toEqual([
    'PUT edges/pair?workspace=personal {"kind":"managed"}',
    'PUT edges/pair?workspace=personal {"kind":"self_hosted"}',
    'PUT selfhost/pools/relay?scope_kind=account {"mode":"mixed"}',
    'PUT selfhost/pools/relay?scope_kind=account {"mode":"self-hosted-only"}',
    'PUT selfhost/pools/relay?scope_kind=account {"mode":"managed-only"}',
  ])
})

test("previewEdgePair posts the same body and returns new_addresses and need_domain", async () => {
  const sent: string[] = []
  const expected = {
    new_addresses: [
      {
        id: "t1",
        name: "game",
        protocol: "udp",
        old_region: "fsn1",
        new_region: "home",
        old_address: "fsn1.example.test:25565",
      },
    ],
    need_domain: [{ id: "t2", name: "api tunnel" }],
  }
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(
      typeof input === "string" ? input : input instanceof URL ? input.href : input.url,
      "http://console.test",
    )
    sent.push(`${init?.method} ${url.pathname.replace("/api/v1/", "")}${url.search} ${init?.body ?? ""}`)
    return json(200, { data: expected })
  }) as typeof fetch
  const preview = await previewEdgePair("personal", { kind: "self_hosted" })
  expect(preview).toEqual(expected)
  expect(sent).toEqual(['POST edges/pair/preview?workspace=personal {"kind":"self_hosted"}'])
})

test("the ufw line names every port once per protocol", () => {
  const port = (protocol: "tcp" | "udp", ports: string) => ({ protocol, ports, use: "relay" as const })
  expect(ufwLine([port("tcp", "443"), port("tcp", "10000-59999"), port("udp", "443"), port("tcp", "443")])).toBe(
    "sudo ufw allow proto tcp to any port 443,10000:59999 && sudo ufw allow proto udp to any port 443",
  )
})

test("after a switch every tunnel with a hostname of one's own is checked, each once", () => {
  const use = (id: number, binding = `d${id}`): WorkspaceDomain["used_by"][number] => ({
    kind: "tunnel",
    id: `t${id}`,
    name: `tunnel ${id}`,
    hostname: `h${id}.example.test`,
    domain_binding_id: binding,
    certificate_state: "ready",
  })
  const first = Array.from({ length: 14 }, (_, index) => use(index))
  // A port's tunnel only uses its region's name; one tunnel has names under two domains.
  const found = tunnelsWithOwnNames([{ used_by: [...first, use(20, "")] }, { used_by: [use(3, "d3b"), use(15)] }])
  expect(found.map(({ id }) => id)).toEqual([...first.map(({ id }) => id), "t15"])
  expect(tunnelsWithOwnNames(undefined)).toEqual([])
})
