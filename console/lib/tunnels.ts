"use client"

import { queryOptions } from "@tanstack/react-query"
import { cursorPage } from "@/lib/cursor-pages"
import { traceFrom } from "@/lib/error-reference"
import { allPages, api, ApiError, idempotencyKey, send, type Data } from "@/lib/api"
import { keepWithinWorkspace, queryKeys } from "@/lib/query-keys"

/*
 * The server's tunnel API. Previews and tunnels are one tunnel resource with two lifecycles (plans: "Preview and tunnel
 * strategy"): a preview is a temporary lease on a generated address, a tunnel is durable
 * desired state with routes and domains. Both run on a machine: the console asks the server, which has the machine
 * start the preview or create the tunnel with its own signed proof.
 */

/** One with a tunnel_id was made into that tunnel: it is a preview no more, and in no list of them. */
export type Preview = Data<"/v1/previews">["items"][number]
export type Tunnel = Data<"/v1/tunnels">["items"][number] & {
  /** Where a public TCP or UDP one enters. */
  region?: { id: string; name: string; online: boolean }
}
export type TunnelRoute = Data<"/v1/tunnels/{tunnel_id}/routes">["items"][number]
export type TunnelDomain = Data<"/v1/tunnels/{tunnel_id}/domains">["items"][number]
export type TunnelHealth = Data<"/v1/tunnels/{tunnel_id}/status">

const previewPath = (id: string) => `previews/${encodeURIComponent(id)}`
const tunnelPath = (id: string) => `tunnels/${encodeURIComponent(id)}`

export const tunnelKeys = {
  tunnel: queryKeys.tunnel,
  health: (id: string) => ["tunnel", id, "health"] as const,
  routes: queryKeys.tunnelRoutes,
  domains: (id: string) => ["tunnel", id, "domains"] as const,
}

type PublicationPage = Omit<Data<"/v1/publications">, "items"> & { items: (Preview | Tunnel)[] | null }
export type PublicationFilters = { workspace: string; q: string; page: number; state: string; machine?: string }

/**
 * One page of the workspace's tunnels and previews together, what runs first, searched, filtered and counted by the
 * server. Without a `state` the ended ones are left out; `counts` says how many each state has. `["tunnels"]` is the
 * prefix of this list: refresh it after any change to either.
 */
export const publicationsQuery = (options: PublicationFilters) =>
  queryOptions({
    queryKey: queryKeys.publications(options.workspace, options),
    queryFn: async ({ signal }) => {
      let counts = { live: 0, paused: 0, ended: 0 }
      const page = await cursorPage<Preview | Tunnel, PublicationPage>(
        "publications",
        {
          workspace: options.workspace,
          ...(options.q && { q: options.q }),
          ...(options.state && { state: options.state }),
          ...(options.machine && { machine_id: options.machine }),
        },
        options.page,
        signal,
        (raw) => {
          counts = raw.counts
          return raw
        },
      )
      return { ...page, counts }
    },
    placeholderData: keepWithinWorkspace(options.workspace),
    refetchInterval: 15_000,
  })

/** One page of the workspace's tunnels (deleted ones are left out by the server). */
export const tunnelsPageQuery = (options: { workspace: string; q: string; page: number; machine?: string }) =>
  queryOptions({
    queryKey: queryKeys.tunnelsPage(options.workspace, options),
    queryFn: ({ signal }) =>
      cursorPage<Tunnel>(
        "tunnels",
        {
          workspace: options.workspace,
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
    // An address change settles within seconds: follow it closely while it is moving.
    refetchInterval: (query) => (query.state.data?.address_change?.state === "moving" ? 3_000 : 10_000),
  })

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
      (await allPages<TunnelRoute>(`${tunnelPath(id)}/routes`, {}, signal)).items.filter(
        (route) => route.desired_state !== "deleted",
      ),
  })

export const domainsQuery = (id: string) =>
  queryOptions({
    queryKey: tunnelKeys.domains(id),
    queryFn: async ({ signal }) => (await allPages<TunnelDomain>(`${tunnelPath(id)}/domains`, {}, signal)).items,
    // Domains move through DNS and certificate states on their own; settled ones rarely change.
    refetchInterval: (query) => (query.state.data?.every((domain) => domain.state === "ready") ? 60_000 : 15_000),
  })

/**
 * A change to a preview or tunnel resource. Every one carries an idempotency key, and changes to
 * an existing resource carry its ETag, so an edit made from an outdated page is refused (412)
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

/** Changes who can open a running preview; its address stays. */
export const patchPreview = (id: string, access_mode: Preview["access_mode"]) =>
  change<Preview>(previewPath(id), "PATCH", { body: { access_mode } })

/** A preview's current ETag: the lease carries none in its body, so it comes from reading it. Undefined: it is gone. */
async function previewEtag(id: string) {
  const response = await send(`/api/v1/${previewPath(id)}`, { headers: { accept: "application/json" } })
  const etag = response.headers.get("etag")
  if (!response.ok || !etag) {
    if (response.status === 404) return undefined
    throw new ApiError(
      response.status,
      "unavailable",
      "Couldn’t read the tunnel. Try again.",
      undefined,
      undefined,
      traceFrom(response),
    )
  }
  return etag
}

/** Stops a preview; one that changed since it was read is still the one being stopped. */
export async function stopPreview(id: string) {
  const etag = await previewEtag(id)
  if (etag) await change(previewPath(id), "DELETE", { etag })
}

export const previewQuery = (id: string) =>
  queryOptions({
    queryKey: queryKeys.preview(id),
    queryFn: ({ signal }) => api<Preview>(previewPath(id), { signal }),
  })

/** Whether a preview's address routes: ready, or ready while its app does not answer yet. */
export const isRouting = (preview: Preview) => preview.state === "ready" || preview.state === "origin_unavailable"

/**
 * How often to re-read a preview that may still change: `false` once it ended (expired, stopped,
 * failed) and, with `untilReady`, once it is ready. A page that is not shown never polls: the
 * query client leaves refetchIntervalInBackground off.
 */
export const previewPoll =
  (ms: number, untilReady = false) =>
  (query: { state: { data?: Preview } }) => {
    const data = query.state.data
    const settled =
      data &&
      (["expired", "stopped"].includes(data.state) ||
        data.allocation_state === "failed" ||
        (untilReady && isRouting(data)))
    return settled ? false : ms
  }

/** Turns a live preview into a tunnel: same address, access and domains, no time limit. Returns the tunnel's ID. */
export async function makePermanent(id: string, name: string) {
  const etag = await previewEtag(id)
  return resourceId(
    await change<OperationOrResource>(`${previewPath(id)}/make-permanent`, "POST", { etag, body: { name } }),
  )
}

/** A fresh owner session per create (3 to 128 characters, no whitespace); the machine binds it on first dispatch. */
function ownerSessionId() {
  return `console_${idempotencyKey()}`
}

/**
 * Starts a preview from the console. The server records the lease and hands it to the machine's
 * Paperboat service (a background lease, like `pb preview --background --ttl`), which connects
 * it; the answer is either the lease or the operation still connecting it. Returns its ID.
 */
export async function createPreview(input: {
  machineId: string
  workspace: string
  port: number
  access: Preview["access_mode"]
  hours: number
  /** An address on one of your domains, besides the generated one. */
  hostname?: string
}) {
  const result = await change<{ kind: string; id: string; resource_id?: string }>(
    `previews?workspace=${encodeURIComponent(input.workspace)}`,
    "POST",
    {
      body: {
        workspace: input.workspace,
        owner_machine_id: input.machineId,
        owner_session_id: ownerSessionId(),
        owner_session_kind: "foreground",
        target: { scheme: "http", address: `localhost:${input.port}` },
        access_mode: input.access,
        expires_at: new Date(Date.now() + input.hours * 3_600_000).toISOString(),
        domains: input.hostname ? [input.hostname] : [],
      },
    },
  )
  return result.kind === "operation" ? result.resource_id! : result.id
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
  scheme: "http" | "tcp" | "udp"
  /** Which of your own regions a TCP or UDP one enters through; the primary one without. */
  region?: string
  /** It gets a name on your domain next, which needs a port that is free in every region. */
  ownDomain?: boolean
  /** A TCP one that serves UDP too, on the same port. */
  alsoUdp?: boolean
  /** Its time limit; 0 for none. */
  hours: number
  /** The person said yes to sharing a service that is often abused (`confirm_abused_service`). */
  acknowledge: boolean
}) => {
  const origin = (scheme: string) => ({
    scheme,
    address: `localhost:${input.port}`,
    ...(input.acknowledge && { acknowledge_abuse_risk: true }),
  })
  return change<Tunnel>(`machines/${encodeURIComponent(input.machineId)}/tunnels`, "POST", {
    body: {
      workspace: input.workspace,
      name: input.name,
      ...(input.subdomain && { subdomain: input.subdomain }),
      access_mode: input.access,
      ...(input.region && { region: input.region }),
      ...(input.ownDomain && { own_domain: true }),
      ...(input.hours > 0 && { expires_at: new Date(Date.now() + input.hours * 3_600_000).toISOString() }),
      origin: origin(input.scheme),
      ...(input.alsoUdp && { udp_origin: origin("udp") }),
    },
  })
}

/** Files that open in the browser from a shared-file preview; anything else downloads. */
export function opensInBrowser(file: { name: string; type: string }) {
  return (
    /^(text\/|image\/|video\/|audio\/)/.test(file.type) ||
    file.type === "application/pdf" ||
    /\.(html?|md|markdown|txt|pdf|png|jpe?g|gif|webp|svg|json|csv)$/i.test(file.name)
  )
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

/** Your own regions, none for a workspace on Paperboat's edges; `default_hostname` is where a port enters unless one is chosen. */
export const ownRegionsQuery = (workspace: string) =>
  queryOptions({
    queryKey: ["tunnels", "regions", workspace] as const,
    queryFn: ({ signal }) =>
      api<{ default_hostname?: string; regions: { id: string; name: string; hostname?: string; online: boolean; primary: boolean }[] }>(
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
    address: string
    preserve_host: boolean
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

/** What creating a preview or tunnel answers: the resource, or the operation still making it. */
export type OperationOrResource = { kind: string; id: string; resource_id?: string }
export const resourceId = (result: OperationOrResource) =>
  result.kind === "operation" ? result.resource_id! : result.id

/** Whether a live preview can become a tunnel: a file shared from a machine cannot, a tunnel only forwards to a service. */
export const canMakePermanent = (preview: Preview) => preview.target.scheme !== "file"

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
  // A shared file: the machine serves the file itself (a shared Inbox file).
  if (origin.scheme === "file") return origin.address.split("/").pop() ?? origin.address
  const address = origin.address.replace(/^127\.0\.0\.1(?=:)/, "localhost")
  return origin.scheme === "http" ? address : `${origin.scheme}://${address}`
}

export type IPRules = { allow: string[]; deny: string[] }
export type SavedIPRules = IPRules & { notes: string[] }

const rulesPath = (kind: "tunnel" | "preview", id: string) =>
  `${kind === "tunnel" ? tunnelPath(id) : previewPath(id)}/ip-rules`

export const ipRulesQuery = (kind: "tunnel" | "preview", id: string) =>
  queryOptions({
    queryKey: ["ip-rules", kind, id] as const,
    queryFn: ({ signal }) => api<SavedIPRules>(rulesPath(kind, id), { signal }),
  })

/** Replaces both lists in one request; a 400 `invalid_ip_rules` names the entry the server refused. */
export const saveIpRules = (kind: "tunnel" | "preview", id: string, rules: IPRules) =>
  api<SavedIPRules>(rulesPath(kind, id), {
    method: "PUT",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(rules),
  })

export type AccessKey = Data<"/v1/tunnels/{tunnel_id}/access-keys">["items"][number]

const accessKeysPath = (kind: "tunnel" | "preview", id: string) =>
  `${kind === "tunnel" ? tunnelPath(id) : previewPath(id)}/access-keys`

export const accessKeysQuery = (kind: "tunnel" | "preview", id: string) =>
  queryOptions({
    queryKey: [kind, id, "access-keys"] as const,
    queryFn: ({ signal }) => api<{ items: AccessKey[] }>(accessKeysPath(kind, id), { signal }),
  })

/** The answer carries the key itself, which the server never shows again. */
export const createAccessKey = (kind: "tunnel" | "preview", id: string, name: string) =>
  api<AccessKey & { secret: string }>(accessKeysPath(kind, id), {
    method: "POST",
    headers: { "content-type": "application/json" },
    body: JSON.stringify({ name }),
  })

export const deleteAccessKey = (kind: "tunnel" | "preview", id: string, key: string) =>
  api(`${accessKeysPath(kind, id)}/${encodeURIComponent(key)}`, { method: "DELETE" })

export type ViewerPolicy = Data<"/v1/browser-access/policies/{resource_kind}/{resource_id}/{route_id}">
/** One route of a preview or tunnel: a viewer policy is kept per route. */
export type ViewerTarget = { kind: "tunnel" | "preview"; id: string; routeId: string }

const viewerPolicyPath = ({ kind, id, routeId }: ViewerTarget) =>
  `browser-access/policies/${kind}/${encodeURIComponent(id)}/${encodeURIComponent(routeId)}`

// Keyed under the resource, so a change to the tunnel (such as its access mode) reads the policy again.
export const viewerPolicyQuery = (target: ViewerTarget) =>
  queryOptions({
    queryKey: [target.kind, target.id, "viewers", target.routeId] as const,
    queryFn: ({ signal }) => api<ViewerPolicy>(viewerPolicyPath(target), { signal }),
  })

/** Replaces the route's whole policy; a stale `expected_generation` is refused as `viewer_policy_conflict`. */
export const saveViewerPolicy = (
  target: ViewerTarget,
  mutation: {
    audience: "owner" | "specific_emails" | "public"
    allowed_emails?: string[]
    expected_generation: number
  },
) =>
  api<ViewerPolicy>(viewerPolicyPath(target), {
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
      return "The new address wasn't ready in time. Try again."
  }
}
