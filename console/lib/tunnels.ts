"use client"

import { queryOptions } from "@tanstack/react-query"
import { cursorPage } from "@/lib/cursor-pages"
import { allPages, api, apiAction, ApiError, idempotencyKey, type Data } from "@/lib/api"
import { keepWithinWorkspace, queryKeys } from "@/lib/query-keys"

/*
 * The server's tunnel API. A tunnel is kept until it is deleted, or it is temporary: it has a `lease`, which a pb command
 * or a machine's service renews, and ends with it. Both run on a machine: the console asks the server, which has the
 * machine create the tunnel with its own signed proof.
 */

export type Tunnel = Data<"/v1/tunnels">["items"][number] & {
  /** Where a public TCP or UDP one enters. */
  region?: { id: string; name: string; online: boolean }
}
/** A temporary tunnel; its one route leads to `target`. */
export type TemporaryTunnel = Tunnel & { lease: NonNullable<Tunnel["lease"]>; target: NonNullable<Tunnel["target"]> }
export const isTemporary = (tunnel: Tunnel): tunnel is TemporaryTunnel => Boolean(tunnel.lease)
export type TunnelRoute = Data<"/v1/tunnels/{tunnel_id}/routes">["items"][number]
export type TunnelDomain = Data<"/v1/tunnels/{tunnel_id}/domains">["items"][number]
export type TunnelHealth = Data<"/v1/tunnels/{tunnel_id}/status">

const tunnelPath = (id: string) => `tunnels/${encodeURIComponent(id)}`

export const tunnelKeys = {
  tunnel: queryKeys.tunnel,
  health: (id: string) => ["tunnel", id, "health"] as const,
  routes: queryKeys.tunnelRoutes,
  domains: (id: string) => ["tunnel", id, "domains"] as const,
}

type PublicationPage = Omit<Data<"/v1/tunnels">, "items"> & { items: Tunnel[] | null }
export type PublicationFilters = {
  workspace: string
  q: string
  page: number
  state: string
  machine?: string
  /** Those that lead to this published app or device, by id. */
  service?: string
}

/**
 * One page of the workspace's tunnels, what runs first, searched, filtered and counted by the
 * server. Without a `state` the ended ones are left out; `counts` says how many run and how many are paused. `["tunnels"]` is the
 * prefix of this list: refresh it after any change to one.
 */
export const publicationsQuery = (options: PublicationFilters) =>
  queryOptions({
    queryKey: queryKeys.publications(options.workspace, options),
    queryFn: async ({ signal }) => {
      let counts = { live: 0, paused: 0 }
      const page = await cursorPage<Tunnel, PublicationPage>(
        "tunnels",
        {
          workspace: options.workspace,
          ...(options.q && { q: options.q }),
          ...(options.state && { state: options.state }),
          ...(options.machine && { machine_id: options.machine }),
          ...(options.service && { service_id: options.service }),
        },
        options.page,
        signal,
        (raw) => {
          counts = raw.counts ?? counts
          return raw
        },
      )
      return { ...page, counts }
    },
    placeholderData: keepWithinWorkspace(options.workspace),
    refetchInterval: 15_000,
  })

/**
 * How many tunnels ended, with the list's search and machine. Apart from the list, which does not wait for it: a team
 * keeps thousands of them.
 */
export const endedTunnelsQuery = (options: { workspace: string; q: string; machine?: string }) =>
  queryOptions({
    queryKey: queryKeys.endedTunnels(options.workspace, options),
    queryFn: async ({ signal }) => {
      const query = new URLSearchParams({
        workspace: options.workspace,
        state: "ended",
        limit: "1",
        ...(options.q && { q: options.q }),
        ...(options.machine && { machine_id: options.machine }),
      })
      return (await api<PublicationPage>(`tunnels?${query}`, { signal })).total
    },
    placeholderData: keepWithinWorkspace(options.workspace),
    refetchInterval: 60_000,
  })

/** One page of the workspace's lasting tunnels (deleted ones are left out by the server). */
export const tunnelsPageQuery = (options: { workspace: string; q: string; page: number; machine?: string }) =>
  queryOptions({
    queryKey: queryKeys.tunnelsPage(options.workspace, options),
    queryFn: ({ signal }) =>
      cursorPage<Tunnel>(
        "tunnels",
        {
          workspace: options.workspace,
          lifetime: "lasting",
          ...(options.q && { q: options.q }),
          ...(options.machine && { machine_id: options.machine }),
        },
        options.page,
        signal,
      ),
    placeholderData: keepWithinWorkspace(options.workspace),
    refetchInterval: 15_000,
  })

export const tunnelQuery = (id: string) =>
  queryOptions({
    queryKey: tunnelKeys.tunnel(id),
    queryFn: ({ signal }) => api<Tunnel>(tunnelPath(id), { signal }),
    refetchInterval: tunnelPoll(10_000),
  })

/** Stopped, expired, owner lost (`owner_disconnected` is terminal), past its deadline, or the server says its lease ended. */
export const ended = ({ lease, expires_at }: TemporaryTunnel, now: number) =>
  lease.endpoint_state === "ended" ||
  lease.state === "expired" ||
  lease.state === "stopped" ||
  lease.state === "owner_disconnected" ||
  Date.parse(expires_at ?? lease.deadline) <= now

/** Whether a lasting tunnel's summary says it has ended or lost its machine. */
export const isTunnelEnded = (tunnel: Pick<Tunnel, "summary_code">) =>
  ["stopped", "expired", "tunnel_expired", "owner_disconnected"].includes(tunnel.summary_code)

/** Whether a temporary tunnel's address routes: ready, or ready while its app does not answer yet. */
export const isRouting = ({ lease }: TemporaryTunnel) => lease.state === "ready" || lease.state === "origin_unavailable"

/**
 * How often to re-read a tunnel: closely while its address moves, which settles within seconds, and `false` once a
 * temporary one ended (stopped, expired, owner lost, past its deadline) and, with `untilReady`, once it is ready.
 * Waiting on an unreachable app slows to 3 s so starting it clears the warning without reloading. A page that is not
 * shown never polls: the query client leaves refetchIntervalInBackground off.
 */
export function tunnelPoll(ms: number, untilReady = false) {
  return (query: { state: { data?: Tunnel } }) => {
    const tunnel = query.state.data
    if (tunnel?.address_change?.state === "moving") return 3_000
    if (!tunnel || !isTemporary(tunnel)) return ms
    const settled = ended(tunnel, Date.now()) || (untilReady && tunnel.lease.state === "ready")
    if (settled) return false
    return untilReady && tunnel.lease.state === "origin_unavailable" ? Math.max(ms, 3_000) : ms
  }
}

/**
 * How often the new-tunnel dialog re-reads a lasting tunnel: 1 s while connecting or waiting for a node address, 3 s
 * while waiting for the app on the port, 10 s once live (so stopping/pausing updates the dialog), and `false` once ended
 * or waiting on a custom domain.
 */
export function connectingPoll(tunnel: Tunnel | undefined): number | false {
  if (!tunnel) return 1_000
  if (["pending", "route_unavailable", "connecting"].includes(tunnel.summary_code)) return 1_000
  if (["origin_unreachable", "origin_unavailable"].includes(tunnel.summary_code)) return 3_000
  if (isTunnelEnded(tunnel) || tunnel.summary_code === "custom_domain_required") return false
  return 10_000
}

export const tunnelHealthQuery = (id: string) =>
  queryOptions({
    queryKey: tunnelKeys.health(id),
    queryFn: ({ signal }) => api<TunnelHealth>(`${tunnelPath(id)}/status`, { signal }),
    refetchInterval: 10_000,
  })

export const routesQuery = (id: string) =>
  queryOptions({
    queryKey: tunnelKeys.routes(id),
    queryFn: async ({ signal }) =>
      (await allPages<TunnelRoute>(`${tunnelPath(id)}/routes`, {}, signal)).filter(
        (route) => route.desired_state !== "deleted",
      ),
  })

export const domainsQuery = (id: string) =>
  queryOptions({
    queryKey: tunnelKeys.domains(id),
    queryFn: ({ signal }) => allPages<TunnelDomain>(`${tunnelPath(id)}/domains`, {}, signal),
    // Domains move through DNS and certificate states on their own; settled ones rarely change.
    refetchInterval: (query) => (query.state.data?.every((domain) => domain.state === "ready") ? 60_000 : 15_000),
  })

/**
 * A change to a tunnel. Every one carries an idempotency key, and changes to
 * an existing one carry its ETag, so an edit made from an outdated page is refused (412)
 * instead of overwriting a newer one.
 */
function change<T = unknown>(path: string, method: string, options: { etag?: string; body?: unknown } = {}) {
  return api<T>(path, {
    method,
    headers: {
      "idempotency-key": idempotencyKey(),
      ...(options.etag && { "if-match": options.etag }),
      ...(options.body !== undefined && { "content-type": "application/json" }),
    },
    body: options.body === undefined ? undefined : JSON.stringify(options.body),
  })
}

/** Stops a temporary tunnel; one that changed since it was read is still the one being stopped, one that is gone is stopped. */
export async function stopTunnel(id: string) {
  for (let again = true; ; again = false) {
    try {
      const { etag } = await api<Tunnel>(tunnelPath(id))
      await change(tunnelPath(id), "DELETE", { etag })
      return
    } catch (error) {
      if (error instanceof ApiError && error.status === 404) return
      if (!again || !(error instanceof ApiError && error.status === 412)) throw error
    }
  }
}

/** Keeps a live temporary tunnel: same ID, address, access and domains, no lease and no time limit. */
export async function makePermanent(id: string, name: string) {
  const { etag } = await api<Tunnel>(tunnelPath(id))
  await change(`${tunnelPath(id)}/make-permanent`, "POST", { etag, body: { name } })
}

/** A fresh owner session per create (3 to 128 characters, no whitespace); the machine binds it on first dispatch. */
function ownerSessionId() {
  return `console_${idempotencyKey()}`
}

/**
 * Starts a temporary tunnel from the console. The server records the lease and hands it to the machine's
 * Paperboat service (a background lease, like `pb tunnel --background --ttl`), which connects
 * it; the answer is either the tunnel or the operation still connecting it. Returns its ID.
 */
export async function createTemporary(input: {
  machineId: string
  workspace: string
  port: number
  access: Tunnel["access_mode"]
  scheme: "http" | "https"
  /** The published service it opens, by id. */
  service?: string
  hours: number
  /** An address on one of your domains, besides the generated one. */
  hostname?: string
}) {
  return resourceId(
    await change<OperationOrResource>("tunnels", "POST", {
      body: {
        workspace: input.workspace,
        ...(input.service
          ? { service: { id: input.service, port: input.port }, origin: { scheme: input.scheme } }
          : { origin: { scheme: input.scheme, address: `localhost:${input.port}` } }),
        access_mode: input.access,
        expires_at: new Date(Date.now() + input.hours * 3_600_000).toISOString(),
        domains: input.hostname ? [input.hostname] : [],
        lease: {
          owner_machine_id: input.machineId,
          owner_session_id: ownerSessionId(),
          owner_session_kind: "foreground",
        },
      },
    }),
  )
}

/**
 * Creates a tunnel from the console: the server asks the machine, which creates it with its own signed request, the
 * only kind the control plane accepts.
 */
export const createTunnel = (input: {
  machineId: string
  workspace: string
  name: string
  /** The name its address starts with; a random one without. */
  subdomain?: string
  port: number
  access: Tunnel["access_mode"]
  scheme: "http" | "https" | "tcp" | "udp"
  /** The published service it opens, by id: the server knows its address. */
  service?: string
  /** Which of your own regions a TCP or UDP one enters through; the primary one without. */
  region?: string
  /** A TCP one that serves UDP too, on the same port. */
  alsoUdp?: boolean
  /** Its time limit; 0 for none. */
  hours: number
  /** The person said yes to sharing a service that is often abused (`confirm_abused_service`). */
  acknowledge: boolean
}) => {
  const origin = (scheme: string) => ({
    scheme,
    ...(!input.service && { address: `localhost:${input.port}` }),
    ...(input.acknowledge && { acknowledge_abuse_risk: true }),
  })
  return change<Tunnel>(`machines/${encodeURIComponent(input.machineId)}/tunnels`, "POST", {
    body: {
      workspace: input.workspace,
      name: input.name,
      ...(input.subdomain && { subdomain: input.subdomain }),
      access_mode: input.access,
      ...(input.region && { region: input.region }),
      ...(input.hours > 0 && { expires_at: new Date(Date.now() + input.hours * 3_600_000).toISOString() }),
      ...(input.service && { service: { id: input.service, port: input.port } }),
      origin: origin(input.scheme),
      ...(input.alsoUdp && { udp_origin: origin("udp") }),
    },
  })
}

/** Pauses a tunnel known only by id (its ETag comes from reading it); one already paused or gone is left as it is. */
export async function pauseTunnelById(id: string) {
  let tunnel: Tunnel
  try {
    tunnel = await api<Tunnel>(tunnelPath(id))
  } catch (error) {
    if (error instanceof ApiError && error.status === 404) return
    throw error
  }
  if (tunnel.desired_state !== "active") return
  try {
    await pauseTunnel(tunnel)
  } catch (error) {
    // Deleted or changed since it was read: no longer running as it was, which is all a switch needs.
    if (!(error instanceof ApiError && (error.status === 404 || error.status === 412))) throw error
  }
}

export const pauseTunnel = (tunnel: Tunnel) => change(`${tunnelPath(tunnel.id)}/pause`, "POST", { etag: tunnel.etag })
export const resumeTunnel = (tunnel: Tunnel) => change(`${tunnelPath(tunnel.id)}/resume`, "POST", { etag: tunnel.etag })
export const deleteTunnel = (tunnel: Tunnel) => change(tunnelPath(tunnel.id), "DELETE", { etag: tunnel.etag })
/** Naming `access_mode`, even the one it has, ends the access of everyone on its list of people. */
export const patchTunnel = (
  tunnel: Tunnel,
  patch: { name?: string; access_mode?: Tunnel["access_mode"]; subdomain?: string; expires_at?: null },
) => change<Tunnel>(tunnelPath(tunnel.id), "PATCH", { etag: tunnel.etag, body: patch })

/** The server's rule for a tunnel address label (tunnelv1 validateSubdomain): 3–63 lowercase letters, digits, hyphens. */
export const subdomainPattern = /^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$/

/** Whether the tunnel could take `subdomain` as its address now: valid, not reserved, not taken by any account. */
export const subdomainAvailabilityQuery = (id: string, subdomain: string) =>
  queryOptions({
    queryKey: ["tunnel", id, "subdomain", subdomain] as const,
    queryFn: ({ signal }) =>
      api<Data<"/v1/tunnels/{tunnel_id}/subdomain-availability">>(
        `${tunnelPath(id)}/subdomain-availability?${new URLSearchParams({ subdomain })}`,
        { signal },
      ),
    retry: false,
    staleTime: 10_000,
  })

/**
 * The same for a tunnel about to be made in the workspace, and the domain its address will be under; an empty name asks
 * only for that.
 */
export const newSubdomainQuery = (workspace: string, subdomain: string) =>
  queryOptions({
    queryKey: ["tunnels", "subdomain", workspace, subdomain] as const,
    queryFn: ({ signal }) =>
      api<Data<"/v1/tunnels/subdomain-availability">>(
        `tunnels/subdomain-availability?${new URLSearchParams({ subdomain, workspace, protocol: "http" })}`,
        { signal },
      ),
    retry: false,
    staleTime: 10_000,
  })

/** Your own regions, none for a workspace on Paperboat's edges. */
export const ownRegionsQuery = (workspace: string) =>
  queryOptions({
    queryKey: ["tunnels", "regions", workspace] as const,
    queryFn: ({ signal }) =>
      api<{ regions: { id: string; name: string; online: boolean; primary: boolean }[] }>(
        `regions/own?workspace=${encodeURIComponent(workspace)}`,
        { signal },
      ),
  })

/** Whether a name can start an address: the server's rules, said before asking it. */
export const wellFormedSubdomain = (name: string) =>
  subdomainPattern.test(name) && !/^\d+$/.test(name) && !name.startsWith("xn--")

export type RouteInput = {
  name: string
  protocol: TunnelRoute["protocol"]
  host_match: TunnelRoute["host_match"]
  path_prefix: string | null
  origin: {
    scheme: TunnelRoute["origin"]["scheme"]
    /** Not read with a `service`, whose address the server knows. */
    address: string
    service?: { id: string; port: number }
    preserve_host: boolean
    host_override?: string | null
    tls?: Partial<NonNullable<TunnelRoute["origin"]["tls"]>>
    acknowledge_abuse_risk?: true
  }
  /** Where a TCP or UDP route enters, of your own regions; the primary one without. */
  region?: string
}

/** Creates a route and returns its ID (from the route, or from the operation still applying it). */
export async function createRoute(tunnelId: string, input: RouteInput) {
  const result = await change<{ kind: string; id: string; resource_id?: string }>(
    `${tunnelPath(tunnelId)}/routes`,
    "POST",
    { body: input },
  )
  return result.kind === "operation" ? result.resource_id! : result.id
}
/** A route's header, path-prefix and redirect rules (http routes), applied by the edge before your app. */
export type RouteRules = NonNullable<TunnelRoute["rewrite_rules"]>
export type RouteHeaderRule = NonNullable<RouteRules["request_headers"]>[number]
export type RouteRedirect = NonNullable<RouteRules["redirects"]>[number]

export const patchRoute = (
  route: TunnelRoute,
  patch: Partial<RouteInput> & { desired_state?: "active" | "disabled"; rewrite_rules?: RouteRules },
) =>
  change(`${tunnelPath(route.tunnel_id)}/routes/${encodeURIComponent(route.id)}`, "PATCH", {
    etag: route.etag,
    body: patch,
  })
export const deleteRoute = (route: TunnelRoute) =>
  change(`${tunnelPath(route.tunnel_id)}/routes/${encodeURIComponent(route.id)}`, "DELETE", { etag: route.etag })

/** A route name from its hostname and path, readable in `pb tunnel route list`. */
export const routeName = (hostname: string | null, path: string | null) =>
  `${hostname ? hostname.replace(/^\*\./, "wildcard.") : "main"}${path ?? ""}`
    .replace(/[^A-Za-z0-9_.-]+/g, "-")
    .replace(/^[^A-Za-z0-9]+/, "")
    .slice(0, 63)

/** Deletes a route by ID, reading the ETag it needs. */
export async function removeRouteById(tunnelId: string, routeId: string) {
  const route = await api<TunnelRoute>(`${tunnelPath(tunnelId)}/routes/${encodeURIComponent(routeId)}`)
  await deleteRoute(route)
}

export const addDomain = (tunnelId: string, hostname: string, routeId: string) =>
  change(`${tunnelPath(tunnelId)}/domains`, "POST", { body: { hostname, route_id: routeId } })
export const removeDomain = (domain: TunnelDomain) =>
  change(`${tunnelPath(domain.tunnel_id)}/domains/${encodeURIComponent(domain.id)}`, "DELETE", { etag: domain.etag })

/** What creating a tunnel answers: the resource, or the operation still making it. */
export type OperationOrResource = { kind: string; id: string; resource_id?: string }
export const resourceId = (result: OperationOrResource) =>
  result.kind === "operation" ? result.resource_id! : result.id

/** The ends a link can have, in seconds: a shared file's, and a recording's first ones. */
export const linkEnds = [
  { value: 3_600, label: "In 1 hour" },
  { value: 8 * 3_600, label: "In 8 hours" },
  { value: 24 * 3_600, label: "In 24 hours" },
]

/** Whether a temporary tunnel can be kept: a file shared from a machine cannot, a lasting tunnel only forwards to a service. */
export const canMakePermanent = (tunnel: TemporaryTunnel) => tunnel.target.scheme !== "file"

/** The host a resource answers on, without the scheme, for display. */
export const hostOf = (url: string) => url.replace(/^[a-z]+:\/\//, "").replace(/\/$/, "")
/** A tunnel's address split into its label and its base domain, whatever domain the server serves: "calm-summer-3476.example.test" → "calm-summer-3476" and ".example.test". */
export function addressParts(endpoint: string) {
  const host = hostOf(endpoint)
  const dot = Math.max(host.indexOf("."), 0)
  return { label: host.slice(0, dot), base: host.slice(dot) }
}
/**
 * What leads to a tunnel: its https link, or a TCP or UDP service's host:port. A private TCP tunnel has no address: pb
 * opens it on one of its owner's machines.
 */
export const tunnelAddress = (tunnel: Tunnel) =>
  isPrivatePort(tunnel) ? `pb access tunnel ${tunnel.name}` : tunnel.stable_endpoint
export const isPrivatePort = (tunnel: Tunnel) => tunnel.access_mode === "private" && tunnel.target?.scheme === "tcp"
/** Whether a browser can open a tunnel's address; one that serves only TCP or UDP ports is a host:port. */
export const isWebAddress = (address: string) => address.startsWith("https://")
export const urlOf = (host: string) => (/^[a-z]+:\/\//.test(host) ? host : `https://${host}`)

/** Where traffic goes on the machine, written the way people type it: `localhost:3000`. */
export function originLabel(origin: { scheme: string; address: string }) {
  if (origin.scheme === "unix") return `unix:${origin.address}`
  // Files and folders of the machine, by their ids: it serves them itself.
  if (origin.scheme === "file") {
    const shared = origin.address.split(",").length
    return shared === 1 ? "Shared file" : `${shared} shared files`
  }
  const address = origin.address.replace(/^127\.0\.0\.1(?=:)/, "localhost")
  return origin.scheme === "http" ? address : `${origin.scheme}://${address}`
}

export type IPRules = { allow: string[]; deny: string[] }
export type SavedIPRules = IPRules & { notes: string[] }

const rulesPath = (id: string) => `${tunnelPath(id)}/ip-rules`

export const ipRulesQuery = (id: string) =>
  queryOptions({
    queryKey: ["ip-rules", id] as const,
    queryFn: ({ signal }) => api<SavedIPRules>(rulesPath(id), { signal }),
  })

/** Replaces both lists in one request; a 400 `invalid_ip_rules` names the entry the server refused. */
export const saveIpRules = (id: string, rules: IPRules) =>
  api<SavedIPRules>(rulesPath(id), {
    method: "PUT",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(rules),
  })

export type AccessKey = Data<"/v1/tunnels/{tunnel_id}/access-keys">["items"][number]

const accessKeysPath = (id: string) => `${tunnelPath(id)}/access-keys`

export const accessKeysQuery = (id: string) =>
  queryOptions({
    queryKey: ["tunnel", id, "access-keys"] as const,
    queryFn: ({ signal }) => api<{ items: AccessKey[] }>(accessKeysPath(id), { signal }),
  })

/** The answer carries the key itself, which the server never shows again. */
export const createAccessKey = (id: string, name: string) =>
  api<AccessKey & { secret: string }>(accessKeysPath(id), {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ name }),
  })

export const deleteAccessKey = (id: string, key: string) =>
  apiAction(`${accessKeysPath(id)}/${encodeURIComponent(key)}`, { method: "DELETE" })

/** Who may open a tunnel in a browser: one list, for every hostname and path of it. */
export type ViewerPolicy = Data<"/v1/browser-access/policies/{resource_kind}/{resource_id}">

const viewerPolicyPath = (id: string) => `browser-access/policies/tunnel/${encodeURIComponent(id)}`

// Keyed under the resource, so a change to the tunnel (such as its access mode) reads the policy again.
export const viewerPolicyQuery = (id: string) =>
  queryOptions({
    queryKey: ["tunnel", id, "viewers"] as const,
    queryFn: ({ signal }) => api<ViewerPolicy>(viewerPolicyPath(id), { signal }),
  })

/** Replaces the tunnel's whole list; a stale `expected_generation` is refused as `viewer_policy_conflict`. */
export const saveViewerPolicy = (
  id: string,
  mutation: {
    audience: "owner" | "specific_emails"
    allowed_emails?: string[]
    expected_generation: number
  },
) =>
  api<ViewerPolicy>(viewerPolicyPath(id), {
    method: "PUT",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(mutation),
  })

/** Why a move to a new address was undone, in words (the codes are the server's operation error codes). */
export function addressChangeReason(code: string | undefined): string {
  switch (code) {
    case "subdomain_taken":
      return "Someone took that name meanwhile."
    case "address_blocked":
      return "That name is blocked."
    case "tunnel_paused":
      return "The tunnel was paused."
    case "tunnel_deleted":
      return "The tunnel was deleted."
    default:
      return "The new address wasn’t ready in time. Try again."
  }
}
