"use client"

import { infiniteQueryOptions, queryOptions, type QueryClient } from "@tanstack/react-query"
import { api, apiAction, ApiError, idempotencyKey, type Data, type Schemas, type Workspace } from "@/lib/api"
import { cursorPageSize } from "@/lib/cursor-pages"
import { normalizeName } from "@/lib/enrollment"
import { queryKeys } from "@/lib/query-keys"
import { pauseTunnelById, stopTunnel } from "@/lib/tunnels"

/*
 * A workspace's own servers (`/v1/selfhost/...`), each in a region the owner names (servers of one region back each other up).
 * An install line made here adds a Linux server, and the owner chooses what it runs: tunnels, a relay or both. Pools say which
 * servers to use: relays mix with Paperboat's or replace them (account-only); tunnels are served by Paperboat's servers or only
 * by yours, per workspace. Pools name a server's two roles as installations.
 */

export type Capability = "relay" | "tunnel"

export type Installation = Schemas["SelfhostInstallation"]

/** One of your own regions: a name you gave it and the slug machines carry (`id`, never changes). */
export type Region = Schemas["SelfhostRegion"]

/** selfhost.Policy: relay `mixed | self-hosted-only`, tunnel `managed-only | self-hosted-only`. */
export type Pool = Schemas["SelfhostPolicy"]

/** The scope a workspace's nodes and tunnel pool belong to. */
export function scopeOf(workspace: Workspace | undefined) {
  return workspace?.kind === "team"
    ? { kind: "team" as const, id: workspace.id }
    : { kind: "account" as const, id: undefined }
}

export const scopeQuery = (scope: ReturnType<typeof scopeOf>) =>
  new URLSearchParams({ scope_kind: scope.kind, ...(scope.id && { scope_id: scope.id }) })

export const networkKeys = {
  installations: (scope: string) => ["selfhost", "installations", scope] as const,
  servers: (scope: string) => ["selfhost", "servers", scope] as const,
  regions: queryKeys.regions,
  pool: (capability: Capability, scope: string) => ["selfhost", "pool", capability, scope] as const,
}

type InstallationsWire = Data<"/v1/selfhost/installations">

/** One of your own servers. */
export type Server = Schemas["SelfhostServer"]
export type ServerPorts = Schemas["SelfhostServerPorts"]
export type ServerPort = Schemas["SelfhostServerPort"]
export type Join = Schemas["SelfhostJoin"]

/** Every server of the scope, by name. */
export const serversQuery = (scope: ReturnType<typeof scopeOf>) =>
  queryOptions({
    queryKey: networkKeys.servers(`${scope.kind}:${scope.id ?? ""}`),
    queryFn: ({ signal }) => api<Server[]>(`selfhost/servers?${scopeQuery(scope)}`, { signal }),
    // Faster while something is on its way: a port check, a role that moves its work, an update.
    refetchInterval: (query) => (query.state.data?.some(settling) ? 3000 : 10_000),
  })

/** The ports of a server that runs both, before there is one. */
export const portsQuery = queryOptions({
  queryKey: ["selfhost", "ports"],
  queryFn: ({ signal }) => api<ServerPort[]>("selfhost/ports", { signal }),
  staleTime: Infinity,
})

/** A server that is being added. */
export const joinQuery = (id: string) =>
  queryOptions({
    queryKey: ["selfhost", "joins", id],
    queryFn: ({ signal }) => api<Join>(`selfhost/joins/${encodeURIComponent(id)}`, { signal }),
    refetchInterval: (query) => (query.state.data?.server_id ? false : 3000),
  })

/** Your own regions (every region of the scope, empty ones too; Paperboat's regions never appear). */
export const regionsQuery = (scope: ReturnType<typeof scopeOf>) =>
  queryOptions({
    queryKey: networkKeys.regions(`${scope.kind}:${scope.id ?? ""}`),
    queryFn: ({ signal }) => api<Region[]>(`selfhost/regions?${scopeQuery(scope)}`, { signal }),
    refetchInterval: 10_000,
  })

/** The enrolled servers a pool may hold, searched on the server and read page by page (load more). */
export const poolServersQuery = (capability: Capability, scope: ReturnType<typeof scopeOf>, q: string) =>
  infiniteQueryOptions({
    queryKey: [...networkKeys.installations(`${scope.kind}:${scope.id ?? ""}`), "pool-servers", capability, q],
    queryFn: async ({ pageParam, signal }) => {
      const query = new URLSearchParams({ limit: String(cursorPageSize), capability, enrollment_state: "enrolled" })
      for (const [key, value] of scopeQuery(scope)) query.set(key, value)
      if (q) query.set("q", q)
      if (pageParam) query.set("cursor", pageParam)
      const page = await api<InstallationsWire>(`selfhost/installations?${query}`, { signal })
      return { items: page.installations ?? [], total: page.pagination.total, next_cursor: page.pagination.next_cursor }
    },
    initialPageParam: "",
    getNextPageParam: (page) => page.next_cursor || undefined,
    refetchInterval: 10_000,
  })

export const poolQuery = (capability: Capability, scope: ReturnType<typeof scopeOf>) => {
  const effective = capability === "relay" ? scopeOf(undefined) : scope
  return queryOptions({
    queryKey: networkKeys.pool(capability, `${effective.kind}:${effective.id ?? ""}`),
    queryFn: ({ signal }) => api<Pool>(`selfhost/pools/${capability}?${scopeQuery(effective)}`, { signal }),
  })
}

const write = <T>(path: string, method: string, body?: unknown) =>
  api<T>(path, {
    method,
    headers: { "idempotency-key": idempotencyKey(), "content-type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  })

/** Makes the install line for a new server. It is shown once: the server keeps only a hash of its token. */
export const createJoin = (scope: ReturnType<typeof scopeOf>, server: { region: string; id: string; name: string }) =>
  write<Join>(`selfhost/joins?${scopeQuery(scope)}`, "POST", server)

type Scope = ReturnType<typeof scopeOf>
/** One node as the workspace `scope` has it: without the scope the server takes the signed-in person's own. */
const serverPath = (id: string, action: string, scope: Scope) => `selfhost/servers/${encodeURIComponent(id)}${action}?${scopeQuery(scope)}`

/** Renames a server or changes what it runs. A role that is turned off first moves its work to your other servers. */
export const changeServer = (scope: Scope, server: Server, change: Schemas["SelfhostServerChange"]) =>
  write<Server>(serverPath(server.server_id, "", scope), "PATCH", change)

export const removeServer = (scope: Scope, server: Server) => write(serverPath(server.server_id, "", scope), "DELETE")

/** Asks the server to update to the newest release at its next check-in (within a minute). */
export const updateServer = (scope: Scope, server: Server) => write<Server>(serverPath(server.server_id, "/update", scope), "POST", {})

/** Looks at the server's ports from outside; the server does its part within about a minute. */
export const checkPorts = (scope: Scope, server: Server) => write<Server>(serverPath(server.server_id, "/port-check", scope), "POST", {})

/** Creates a region; its ID never changes (409 `region_exists`: the ID is taken, or the name, which it then names). */
export const createRegion = (scope: ReturnType<typeof scopeOf>, name: string, id: string) =>
  write<Region>(`selfhost/regions?${scopeQuery(scope)}`, "POST", { name, id })

/** The ID suggested for a name ("São Paulo" is sao-paulo). Mirrors regionIDPattern in server/internal/selfhost/regions.go. */
export const regionIdFor = (name: string) =>
  normalizeName(name)
    .replace(/^[^a-z]+/, "")
    .slice(0, 40)
    .replace(/-+$/, "")
export const validRegionId = (id: string) => /^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$/.test(id)

/** Renames only the display name; the slug, machines, pairs and pools are untouched. */
export const renameRegion = (scope: ReturnType<typeof scopeOf>, region: Region, name: string) =>
  write<Region>(`selfhost/regions/${encodeURIComponent(region.id)}?${scopeQuery(scope)}`, "PATCH", { name })

/** Removes an empty region (409 `region_in_use` says what to do first). */
export const deleteRegion = (scope: ReturnType<typeof scopeOf>, region: Region) =>
  apiAction(`selfhost/regions/${encodeURIComponent(region.id)}?${scopeQuery(scope)}`, { method: "DELETE" })

/**
 * After a server is added, changed or removed, a region changes, or the relay pool changes: your regions, servers and pools,
 * and the Relays and Edges tables (Paperboat's relay regions, the workspace's pair of regions) that follow from them.
 */
export const refreshNetwork = (queryClient: QueryClient) =>
  Promise.all([["selfhost"], ["relays"], ["edges"]].map((queryKey) => queryClient.invalidateQueries({ queryKey })))

/** An update the server is still running (it reports each step). */
export const updating = (server: Server) =>
  Boolean(server.update && !["succeeded", "rolled_back", "failed"].includes(server.update.state))

/** Something about the server changes by itself soon. */
const settling = (server: Server) =>
  updating(server) || server.ports.checking || Boolean(server.tunnels.until ?? server.relay.until)

/** The ports that must be open and are not. */
export const closedPorts = (ports: ServerPort[]) => ports.filter((port) => port.state === "closed" && !port.optional)

/** The command that lets a server's ports in with ufw. */
export function ufwLine(ports: ServerPort[]) {
  const rule = (protocol: string) => {
    const open = [
      ...new Set(ports.filter((port) => port.protocol === protocol).map((port) => port.ports.replace("-", ":"))),
    ]
    return open.length ? [`sudo ufw allow proto ${protocol} to any port ${open.join(",")}`] : []
  }
  return [...rule("tcp"), ...rule("udp")].join(" && ")
}

export const savePool = (capability: Capability, scope: ReturnType<typeof scopeOf>, pool: Pool) => {
  const effective = capability === "relay" ? scopeOf(undefined) : scope
  return write<Pool>(`selfhost/pools/${capability}?${scopeQuery(effective)}`, "PUT", {
    mode: pool.mode,
    installation_ids: pool.installation_ids,
  })
}

/** What a region needs, in order: its servers are all ready, some are, none are, or it has none. */
export type RegionState = "ready" | "degraded" | "not_ready" | "empty"

export const regionStateLabel: Record<RegionState, string> = {
  ready: "Ready",
  degraded: "Degraded",
  not_ready: "Not ready",
  empty: "Empty",
}

export function regionState(region: Region): RegionState {
  if (region.machines === 0) return "empty"
  if (region.ready >= region.machines) return "ready"
  return region.ready === 0 ? "not_ready" : "degraded"
}

/** One of a workspace's two regions: one of Paperboat's, or one of your own (the region you named when pairing servers). */
export type PairRegion = Data<"/v1/edges/pair">["primary"]
export type EdgePair = Data<"/v1/edges/pair">
export type PairKind = EdgePair["kind"]

/**
 * The workspace's pair of regions (where its tunnels are served); null while none is
 * assigned (404 edge_pair_unassigned). Machines pick between the two by what they measure.
 */
export const edgePairQuery = (workspace: string) =>
  queryOptions({
    queryKey: ["edges", "pair", workspace],
    queryFn: async ({ signal }) => {
      try {
        return await api<EdgePair>(`edges/pair?${new URLSearchParams({ workspace })}`, { signal })
      } catch (error) {
        if (error instanceof ApiError && error.code === "edge_pair_unassigned") return null
        throw error
      }
    },
    refetchInterval: 30_000,
  })

/** What to save: a region and, if there is one, its backup, of Paperboat (`managed`) or your own (`self_hosted`). */
export type PairChoice = { kind: PairKind; primaryRegion: string; fallbackRegion?: string }

export const saveEdgePair = (workspace: string, choice: PairChoice) =>
  write<EdgePair>(`edges/pair?${new URLSearchParams({ workspace })}`, "PUT", {
    kind: choice.kind,
    primary_region: choice.primaryRegion,
    fallback_region: choice.fallbackRegion,
  })

/** A tunnel still running on the current edges: what blocks a switch (409 tunnels_running). */
export type LiveItem = { id: string; name: string; /** It ends when it is stopped; the others are paused. */ temporary?: boolean }

/** What the server refused a switch for, from its 409 `tunnels_running` error; undefined for any other error. */
export function liveOf(error: unknown): { count: number; items: LiveItem[] } | undefined {
  if (!(error instanceof ApiError) || error.code !== "tunnels_running") return undefined
  const details = (error.details ?? {}) as { count?: number; items?: LiveItem[] }
  const items = Array.isArray(details.items) ? details.items : []
  return { count: Number(details.count ?? items.length), items }
}

/** Ends what is running: temporary tunnels stop, the others pause (they keep their routes). Every item is tried; the first failure is thrown after. */
async function stopLive(items: LiveItem[]) {
  const results = await Promise.allSettled(
    items.map((item) => (item.temporary ? stopTunnel(item.id) : pauseTunnelById(item.id))),
  )
  const failed = results.find((result) => result.status === "rejected")
  if (failed) throw failed.reason
}

/**
 * Switches the pair, stopping whatever the server names as running first and asking again. The server names at
 * most 50 at a time, so a larger workspace takes a few rounds; the stopped items come back so the dialog can
 * say what to start again.
 */
export async function switchEdgesStoppingLive(workspace: string, choice: PairChoice) {
  const stopped: LiveItem[] = []
  for (let round = 0; ; round++) {
    try {
      return { pair: await saveEdgePair(workspace, choice), stopped }
    } catch (error) {
      const live = liveOf(error)
      if (!live || live.items.length === 0 || round >= 10) throw error
      // shortcut: items stopped before a failed round are not remembered for the cutover text, only what a later round stops.
      await stopLive(live.items)
      stopped.push(...live.items)
    }
  }
}
