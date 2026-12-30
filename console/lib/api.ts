"use client"

import {
  queryOptions,
  useQuery,
  useQueryClient,
  type QueryClient,
  type QueryKey,
  type UseQueryOptions,
  type UseQueryResult,
} from "@tanstack/react-query"
import { hashKey } from "@tanstack/react-query"
import { createContext, useContext, useState } from "react"
import type { components, paths } from "@/lib/api-schema"
import { outlivingThePage } from "@/lib/left-behind"
import { queryKeys } from "@/lib/query-keys"
import { allItems, type ServerPage } from "@/lib/all-items"
import { listPageSize, pagePath, type OffsetPage } from "@/lib/offset-page"
import { usageParams, type UsagePeriod } from "@/lib/usage-period"
import { useWorkspaceId } from "@/lib/workspace"
import { withDeadline } from "@/lib/deadline"
import { lockVault } from "@/lib/envvault/crypto"
import { answered, bounded, idempotencyKey, isRead, readAnswer, refusal } from "@/lib/request"
import { sessionVerdict } from "@/lib/session-verdict"
import { untilNotLeaving, watchLeaving } from "@/lib/session-redirect"
import { checkResponse } from "@/lib/api-validate"
import { isPhone, phonesInterval } from "@/lib/phones"
import { presence, presenceMatters, presenceRead } from "@/lib/presence"
import { ApiError, isFinalRefusal } from "@/lib/api-error"
import { traceFrom } from "@/lib/error-reference"
import { useHydrated } from "@/lib/use-hydrated"
import { noteBuildHeader } from "@/lib/app-version"
import { maintenance, maintenanceFrom, maintenanceOver, startMaintenance } from "@/lib/maintenance"

export { ApiError, idempotencyKey, isFinalRefusal }

/** What a failure without the server's own words is called. */
export const unavailable = { code: "unavailable", message: "Paperboat is temporarily unavailable." }

/**
 * Asks the console's own origin.
 *
 * Maintenance is decided here and nowhere else: a refused read waits and asks again when it is over, so its page only
 * loads longer; a refused change fails, because only the person may send it again. components/maintenance.tsx covers the page.
 */
export function send(input: string, init?: RequestInit): Promise<Response> {
  const reads = isRead(init)
  return answered(
    {
      timeout: "Paperboat took too long to answer. Try again.",
      network: "Couldn’t reach Paperboat. Check your connection and try again.",
    },
    async () => {
      for (;;) {
        // Waited for only then: the request otherwise starts at once, so that cancelling it reaches fetch.
        if (maintenance()) {
          if (!reads) throw refusedChange()
          await maintenanceOver(init?.signal)
        }
        const response = reads
          ? await fetch(input, bounded(init))
          : await outlivingThePage(init ?? {}, (each) => fetch(input, each))
        noteBuildHeader(response)
        const found = await maintenanceFrom(response)
        if (!found) return response
        startMaintenance(found)
      }
    },
  )
}

/** Read once the cover is gone, beside the button that was pressed. */
const refusedChange = () =>
  new ApiError(503, "maintenance", "Paperboat was under maintenance, so nothing was changed. Try again.")

/**
 * After a 401, asks `/me` what it meant (sessionVerdict): returns when the session is valid, sends
 * an ended session to sign-in, and throws an outage as an error the page can retry.
 */
export function confirmSession(from: string = currentPage()): Promise<void> {
  // Many reads fail together when a session ends: they share one /me check and one redirect.
  confirming ??= checkSession(from).finally(() => (confirming = undefined))
  return confirming
}
let confirming: Promise<void> | undefined
// Set once a sign-in navigation starts: the page stays mounted until the browser leaves it.
let signingIn = false
/** Tests only: a fresh page that has not started a sign-in. */
export function resetSigningInForTests(): void {
  signingIn = false
}
if (typeof window !== "undefined") watchLeaving(window as unknown as Parameters<typeof watchLeaving>[0])

/** The page as it is now: captured before a request so a later redirect returns to it (G-02). */
export function currentPage(): string {
  if (typeof window === "undefined" || !window.location) return ""
  return window.location.pathname + window.location.search
}

async function checkSession(here: string): Promise<void> {
  const session = await send("/api/v1/me", { headers: { accept: "application/json" } })
  const verdict = sessionVerdict(session.status)
  if (verdict === "valid") return
  if (verdict === "ended") {
    lockVault()
    // A navigation already leaving this page (after the session ended, a click to another page
    // becomes a full navigation the proxy sends to sign-in with that page as return_to) keeps the
    // visitor's target: the URL still reads the old page until it commits, so wait it out first.
    await untilNotLeaving()
    // Only send this page to sign-in if the browser is still on it: when it has already moved
    // (a router navigation got its own redirect to sign-in) a second assign would abort that
    // one and return to the wrong page.
    const onAuth = here.startsWith("/auth/") || currentPage().startsWith("/auth/")
    if (signingIn || onAuth || !here || currentPage() !== here) {
      throw new ApiError(401, "unauthenticated", "Your session ended.", undefined, undefined, traceFrom(session))
    }
    signingIn = true
    // Sign-in is a route handler that redirects to WorkOS, so it needs a full navigation.
    // eslint-disable-next-line @next/next/no-location-assign-relative-destination
    window.location.assign(`/auth/sign-in?return_to=${encodeURIComponent(here)}`)
    throw new ApiError(401, "unauthenticated", "Your session ended.", undefined, undefined, traceFrom(session))
  }
  throw new ApiError(
    session.status,
    "unavailable",
    "Paperboat is temporarily unavailable. Try again.",
    undefined,
    undefined,
    traceFrom(session),
  )
}

export async function api<T>(path: string, init?: RequestInit): Promise<T> {
  const here = currentPage()
  // Someone adds, renames, restarts, updates or removes a machine.
  if (init?.method && init.method !== "GET" && /^machine(s|-enrollments)\b/.test(path)) presenceMatters()
  const response = await send(`/api/v1/${path}`, {
    ...init,
    headers: { accept: "application/json", ...init?.headers },
  })
  if (response.status === 401) {
    // With the session confirmed, this one refuses it.
    await confirmSession(here)
    throw new ApiError(
      404,
      "not_found",
      "Paperboat didn’t accept your sign-in for this. Sign out and sign in again.",
      undefined,
      undefined,
      traceFrom(response),
    )
  }
  const body = await readAnswer<T>(response)
  if (!response.ok || body?.data === undefined) throw refusal(response, body?.error, unavailable, sentences)
  return checked(init?.method, path, body.data, response)
}

/**
 * The boundary: `data` that does not match what the OpenAPI document says this operation answers fails here, named
 * (unknown fields are ignored), instead of breaking a page later. Every reader of a control-plane answer calls it.
 */
export function checked<T>(method: string | undefined, path: string, data: T, response?: Response): T {
  const wrong = checkResponse((method ?? "GET").toUpperCase(), path, data)
  if (wrong) {
    const unreadable = new ApiError(
      502,
      "invalid_response",
      "Paperboat’s answer couldn’t be read. Try again. If it keeps failing, contact support.",
      undefined,
      undefined,
      response && traceFrom(response),
    )
    unreadable.cause = wrong
    throw unreadable
  }
  return data
}

/** Errors the console words itself, because it knows what the person can do next. */
const sentences: Record<string, string> = {
  team_private_access_off:
    "The team has not allowed private access to its shared machines. Ask a team owner or admin to turn it on.",
  github_app_not_installed: "Install the Paperboat app on your GitHub account to use its repositories.",
  transfer_too_large:
    "This file is over 2 GB. Switch File transfers to Unlimited in Account, then send it over a direct connection or your own relay.",
  file_transfer_path_not_allowed:
    "Unlimited transfers don’t use Paperboat’s relays. Connect the machines directly or add your own relay.",
  team_sso_required: "This team requires your company’s SSO. Sign out and sign in with your work email.",
  sso_needs_addon: "Single sign-on needs the SSO add-on. Add it under Billing.",
  scim_needs_addon: "Directory sync needs the SCIM add-on. Add it under Billing.",
  addon_unavailable: "This add-on is not available for sale yet.",
  refund_policy_required: "Accept the Refund Policy to add or change an add-on.",
  team_suspended: "This team is suspended. Contact support.",
}

/** For actions the server answers without a body (200/202/204), such as closing a terminal. */
export async function apiAction(path: string, init: RequestInit): Promise<void> {
  const response = await send(`/api/v1/${path}`, {
    ...init,
    headers: { accept: "application/json", "idempotency-key": idempotencyKey(), ...init.headers },
  })
  if (response.ok) return
  throw refusal(response, (await readAnswer(response))?.error, unavailable, sentences)
}

/** Hashes of queries whose data the server rendered with (see `ServerData`). */
export const ServerQueries = createContext<ReadonlySet<string>>(new Set())

/**
 * useQuery for data the console fetches in the browser. Until hydration finishes it reports
 * loading, exactly as the server rendered; otherwise a response that lands before React
 * hydrates a boundary would make the client markup differ from the server's. Data the server
 * prefetched is the exception: both sides render it, so it shows from the first paint.
 *
 * A read that failed with nothing to show stays failed while it is tried again. react-query reports "pending" for
 * each new try, so a polled list would swap its error for placeholders every few seconds.
 */
export function useApiQuery<TQueryFnData, TError = Error, TData = TQueryFnData, TQueryKey extends QueryKey = QueryKey>(
  options: UseQueryOptions<TQueryFnData, TError, TData, TQueryKey>,
): UseQueryResult<TData, TError> {
  const hydrated = useHydrated()
  const fromServer = useContext(ServerQueries).has(hashKey(options.queryKey))
  const query = useQuery(options)
  const [failure, setFailure] = useState<TError | null>(null)
  if (query.error && query.error !== failure) setFailure(query.error)
  if (!hydrated && !fromServer)
    return withFields(query, {
      data: undefined,
      error: null,
      status: "pending",
      isPending: true,
      isError: false,
      isSuccess: false,
    })
  if (failure && query.data === undefined && query.isPending && query.errorUpdateCount)
    return withFields(query, { error: failure, status: "error", isPending: false, isError: true })
  return query
}

/**
 * `query` with some fields replaced. Not a copy: react-query re-renders a component for the fields it read, and
 * spreading reads them all, so every background refresh would draw the page twice more with nothing changed.
 */
export function withFields<T extends object>(query: T, fields: Record<string, unknown>): T {
  return new Proxy(query, { get: (target, key) => (key in fields ? fields[key as string] : Reflect.get(target, key)) })
}

/** Server schemas, generated from server/docs/openapi.json (`bun run api:types`). */
export type Schemas = components["schemas"]

/** The `data` of a path's successful JSON response, as the server documents it. */
export type Data<
  P extends keyof paths,
  M extends "get" | "post" | "put" | "patch" | "delete" = "get",
> = paths[P][M] extends {
  responses: infer R
}
  ? R extends { 200: { content: { "application/json": { data?: infer T } } } }
    ? NonNullable<T>
    : R extends { 201: { content: { "application/json": { data?: infer T } } } }
      ? NonNullable<T>
      : never
  : never

export type Me = Data<"/v1/me">

export type Machine = Schemas["Machine"]
export type MachineState = Machine["state"]

export type MachineOverview = Data<"/v1/machines/overview">

export type Usage = Schemas["ResourceBandwidthHistory"]

const minute = 60_000

export const meQuery = queryOptions({
  queryKey: queryKeys.me,
  queryFn: ({ signal }) => api<Me>("me", { signal }),
  staleTime: 5 * minute,
})

/**
 * Who is signed in, if anyone, for pages a signed-out visitor may open (analytics on the guest
 * join page): a 401 answers null instead of sending them to sign-in. Pages that need an account
 * keep using meQuery, which does.
 */
export async function optionalMe(signal?: AbortSignal): Promise<Me | null> {
  const response = await send("/api/v1/me", { signal, headers: { accept: "application/json" } })
  if (response.status === 401) return null
  const body = await readAnswer<Me>(response)
  if (!response.ok || body?.data === undefined)
    throw new ApiError(
      response.status,
      unavailable.code,
      unavailable.message,
      undefined,
      undefined,
      traceFrom(response, body?.error),
    )
  return checked(undefined, "me", body.data, response)
}

export const optionalMeQuery = queryOptions({
  queryKey: [...queryKeys.me, "optional"] as const,
  queryFn: ({ signal }) => optionalMe(signal),
  staleTime: 5 * minute,
  retry: false,
})

/** The server's published URLs and domains (the discovery response every client reads). */
export type ClientConfiguration = Data<"/v1/client-configuration">

export const clientConfigQuery = queryOptions({
  queryKey: queryKeys.clientConfig,
  queryFn: ({ signal }) => api<ClientConfiguration>("client-configuration", { signal }),
  staleTime: Infinity,
})

/**
 * `sso_required`/`sso_signed_in` (F19): a team that requires SSO you haven't signed in with lists
 * only its name until you do.
 */
export type Workspace = Schemas["Workspace"]

/** Whether a team waits for an SSO sign-in before it can be opened. */
export const needsSso = (workspace: Workspace) => workspace.sso_required === true && workspace.sso_signed_in === false

const personal: Workspace = {
  id: "personal",
  name: "Personal",
  kind: "personal",
  role: "owner",
  // Its real default access is unknown here, so new links start closed.
  default_access: { tunnels: "private" },
}

export const workspacesQuery = queryOptions({
  queryKey: queryKeys.workspaces,
  queryFn: async ({ signal }) => (await api<Data<"/v1/workspaces">>("workspaces", { signal })).items,
  staleTime: 5 * minute,
})

type MachinePage = { items: Machine[]; total: number }

const machinePage = (params: Record<string, string>, signal?: AbortSignal) =>
  api<Data<"/v1/machines">>(`machines?${new URLSearchParams(params)}`, { signal })

async function fetchMachines(params: Record<string, string>, signal?: AbortSignal): Promise<MachinePage> {
  const page = await machinePage(params, signal)
  return { items: page.items, total: page.pagination.total }
}

/**
 * Every machine of the workspace in use (the server leaves revoked ones out), for pickers and name lookups. The
 * Machines table pages on the server instead (lib/machine-list.ts).
 */
export const machinesQuery = (workspace: string) =>
  queryOptions({
    queryKey: queryKeys.machines(workspace),
    // Read for names, so not polled; who shows which are online asks for that (useMachines).
    queryFn: async ({ signal, client, queryKey }) => {
      const items = await allPages<Machine>("machines", { workspace }, signal)
      return presenceRead(client, queryKey, { items, total: items.length })
    },
    select: computers,
  })

/** A list to pick a machine for a terminal, port or folder from: app machines host none. */
const computers = (page: MachinePage): MachinePage => ({
  ...page,
  items: page.items.filter((machine) => !isPhone(machine)),
})

/** Machines in use (revoked and disconnected ones are left out), by state and platform. */
export type MachineSummary = Data<"/v1/machines/summary">

/** Workspace totals from the server (GET /v1/machines/summary), never counted from a loaded list. */
export const machineSummaryQuery = (workspace: string) =>
  queryOptions({
    queryKey: queryKeys.machineSummary(workspace),
    queryFn: ({ signal }) => api<MachineSummary>(`machines/summary?${new URLSearchParams({ workspace })}`, { signal }),
    // A presence answer that changes re-reads it at once (lib/presence.ts); this catches the machines on other pages.
    refetchInterval: 60_000,
  })

/** Server-side search by name or ID, for workspaces too large to list. */
export const machineSearchQuery = (workspace: string, q: string) =>
  queryOptions({
    queryKey: ["machines", workspace, "search", q],
    queryFn: ({ signal }) => fetchMachines({ limit: "20", workspace, q }, signal),
    select: computers,
    staleTime: 30_000,
  })

export const machineQuery = (id: string) =>
  queryOptions({
    queryKey: queryKeys.machine(id),
    queryFn: async ({ signal, client, queryKey }) =>
      presenceRead(client, queryKey, await api<Machine>(`machines/${encodeURIComponent(id)}`, { signal })),
    ...presence,
  })

/** Seat limits and the install command exist for the personal workspace only. */
export const machineOverviewQuery = queryOptions({
  queryKey: queryKeys.machineOverview,
  queryFn: ({ signal }) => api<MachineOverview>("machines/overview", { signal }),
})

/** The console's proxy gives a usage read 10 s; the browser gives up just after. */
export const usageTimeoutMs = 12_000

/**
 * How every usage read behaves: one attempt with a short deadline, so its card shows the failure and
 * Retry instead of placeholders through three slow attempts.
 */
export const usageRead = (params: () => URLSearchParams) => ({
  queryFn: async ({ signal }: { signal: AbortSignal }): Promise<Usage> => {
    const within = withDeadline(signal, usageTimeoutMs)
    const asked = Object.fromEntries(params())
    let first: Usage | undefined
    // Every resource's row: the totals and the series are the same on each page.
    const items = await allItems<Usage["items"][number]>(async (at) => {
      const page = await api<Usage>(`usage?${new URLSearchParams({ ...asked, ...at })}`, { signal: within })
      first ??= page
      return page
    })
    return { ...first!, items }
  },
  retry: false as const,
})

export const usageQuery = (workspace: string, period: UsagePeriod) =>
  queryOptions({
    queryKey: queryKeys.usage(workspace, period),
    ...usageRead(() => usageParams(workspace, period)),
    staleTime: 5 * minute,
  })

export const usageSinceParams = (workspace: string, start: string) =>
  new URLSearchParams({ start, end: new Date().toISOString(), limit: "200", workspace })

/** Usage from `start` until now: the billing period, shared by the allowance and bandwidth cards. */
export const usageSinceQuery = (workspace: string, start: string) =>
  queryOptions({
    queryKey: ["usage-since", workspace, start],
    ...usageRead(() => usageSinceParams(workspace, start)),
    enabled: Boolean(workspace && start),
    staleTime: 5 * minute,
  })

export type PathMode = "direct" | "relay" | "edge"

/** Whose infrastructure carried traffic: any, Paperboat's relays and edges, or self-hosted ones. */
export type TrafficSource = "all" | "managed" | "self_hosted"

/** A path, or what the paths leave of the total: nothing, unless the server's sums disagree. */
export type TrafficPart = PathMode | "other"

export type TrafficBreakdown = {
  upload: number
  download: number
  byPath: Record<TrafficPart, number>
}

type Measured = Pick<Usage["totals"], "upload_bytes" | "download_bytes" | "by_path">

/**
 * Traffic for one source, split by path, from the server's aggregates (the whole period or one bucket). Direct
 * (peer-to-peer) traffic crosses no relay or edge, so it counts only for "all". What the paths leave of the total is
 * "other", so the parts always add up to it.
 */
export function trafficBreakdown(measured: Measured, source: TrafficSource): TrafficBreakdown {
  const result: TrafficBreakdown = { upload: 0, download: 0, byPath: { direct: 0, relay: 0, edge: 0, other: 0 } }
  for (const path of measured.by_path) {
    if (source !== "all" && path.hosting !== source) continue
    result.upload += path.upload_bytes
    result.download += path.download_bytes
    result.byPath[path.mode] += path.upload_bytes + path.download_bytes
  }
  if (source !== "all") return result
  const { upload_bytes: upload, download_bytes: download } = measured
  const { direct, relay, edge } = result.byPath
  return {
    upload,
    download,
    byPath: { direct, relay, edge, other: Math.max(0, upload + download - direct - relay - edge) },
  }
}

export type UpdateObservation = Schemas["UpdateObservation"]
export type UpdateState = UpdateObservation["state"]

/**
 * Starting an update is a maintenance approval the owner requests and then approves, the same
 * two calls `pb` makes. The machine performs it on its next maintenance check.
 */
export async function approveUpdate(workspace: string, machineId: string, targetVersion: string): Promise<void> {
  const machine = encodeURIComponent(machineId)
  const selector = `?workspace=${encodeURIComponent(workspace)}`
  const approval = await api<Data<"/v1/machines/{machine_id}/maintenance-approvals", "post">>(
    `machines/${machine}/maintenance-approvals${selector}`,
    {
      method: "POST",
      headers: { "content-type": "application/json", "idempotency-key": idempotencyKey() },
      body: JSON.stringify({ action: "update", target_version: targetVersion, reason: "Approved from the console" }),
    },
  )
  await api(`machines/${machine}/maintenance-approvals/${encodeURIComponent(approval.id)}/approve${selector}`, {
    method: "POST",
  })
}

/** One of Paperboat's edge regions (tunnels). Nodes are never listed: users see regions. */
export type Edge = Data<"/v1/edges">["items"][number]

export const edgesQuery = queryOptions({
  queryKey: ["edges"],
  queryFn: ({ signal }) => allPages<Edge>("edges", {}, signal),
  staleTime: 60_000,
})

/** One of Paperboat's relay regions. The account's own relays are its installations. */
export type Relay = Data<"/v1/relays">["items"][number]

export const relaysQuery = queryOptions({
  queryKey: ["relays"],
  queryFn: ({ signal }) => allPages<Relay>("relays", {}, signal),
  staleTime: 60_000,
})

/** How long this machine took to reach a region's edges or relays (best of the region), as the machine measured it. Display only. */
export type NodeLatency = Data<"/v1/machines/{machine_id}/network-latency">["items"][number]

export const machineLatencyQuery = (machineId: string) =>
  queryOptions({
    queryKey: ["machine-latency", machineId],
    queryFn: ({ signal }) =>
      api<Data<"/v1/machines/{machine_id}/network-latency">>(
        `machines/${encodeURIComponent(machineId)}/network-latency`,
        { signal },
      ),
    staleTime: 60_000,
    refetchInterval: 120_000,
  })

/** Changes what is given: a new name, or a device type ("" returns to the detected one). */
export function updateMachine(id: string, patch: { alias?: string; device_type?: string }): Promise<Machine> {
  return api<Machine>(`machines/${encodeURIComponent(id)}`, {
    method: "PATCH",
    headers: { "content-type": "application/json" },
    body: JSON.stringify(patch),
  })
}

export function removeMachine(id: string): Promise<unknown> {
  return api(`machines/${encodeURIComponent(id)}`, { method: "DELETE" })
}

/** Forgets one send that waits for one of the reader's app machines. */
export const cancelPhoneSend = (phone: string, send: string) =>
  apiAction(`apps/${encodeURIComponent(phone)}/deliveries/${encodeURIComponent(send)}`, { method: "DELETE" })

/** Who the machine belongs to, from the signed-in account's point of view. */
export function machineOwner(machine: Machine, me: Me | undefined): "you" | "team" | "shared" | undefined {
  if (machine.owner_team_id) return "team"
  if (!me || !machine.owner_account) return
  return machine.owner_account === me.id ? "you" : "shared"
}

/** Who the machine belongs to, in words: "You", the team's name or "Shared with you"; nothing until that is known. */
export function useOwnerName(machine: Machine): string | undefined {
  const { data: me } = useApiQuery(meQuery)
  const teams = useApiQuery(workspacesQuery)
  const owner = machineOwner(machine, me)
  if (owner === "team") return teams.data?.find((team) => team.id === machine.owner_team_id)?.name ?? "Your team"
  return owner === "you" ? "You" : owner === "shared" ? "Shared with you" : undefined
}

/**
 * Whether you may change what the workspace shares (settings.manage in server/internal/teams/roles.go): your personal
 * workspace, or a team you own or administer. True until the workspace is known, so a button does not appear late.
 */
export const managesWorkspace = (workspace: Pick<Workspace, "kind" | "role"> | undefined) =>
  !workspace || workspace.kind === "personal" || workspace.role === "owner" || workspace.role === "admin"

/** The selected workspace, falling back to Personal when the saved one is no longer available. */
export function useWorkspace(): Workspace | undefined {
  const id = useWorkspaceId()
  const { data, isError } = useApiQuery(workspacesQuery)
  const hydrated = useHydrated()
  // Personal always exists, so a failed workspace list must not block the rest of the console.
  // It is known before the list is read too, so its pages ask for their own data at once.
  if (isError || (!data && hydrated && id === personal.id)) return personal
  return data?.find((workspace) => workspace.id === id) ?? data?.find((workspace) => workspace.kind === "personal")
}

/**
 * The workspace's computers in use, all of them: for a list to choose from, or names. `live` while a list on screen says
 * which are online: at the rate of presence, or a slower one in milliseconds. A page about one machine uses `useMachine`.
 */
export function useMachines(live: boolean | number = false, enabled = true) {
  const workspace = useWorkspace()
  return useApiQuery({
    ...machinesQuery(workspace?.id ?? ""),
    ...(live === true ? presence : live && { refetchInterval: live }),
    enabled: enabled && Boolean(workspace),
    select: (page: MachinePage) => computers(page).items,
  })
}

/** The app machines of the reader's own account, whichever workspace is selected; `enabled` leaves them out. */
export function usePhones(enabled: boolean) {
  return useApiQuery({
    ...machinesQuery("personal"),
    ...presence,
    refetchInterval: phonesInterval,
    enabled,
    select: (page: MachinePage) => page.items.filter(isPhone),
  })
}

/** The machines any list has loaded into this browser, in one workspace or all of them. */
export function loadedMachines(client: QueryClient, workspace?: string): Machine[] {
  const lists = client.getQueriesData<{ items?: Machine[] }>({
    queryKey: ["machines", ...(workspace ? [workspace] : [])],
  })
  const machines = lists.flatMap(([, page]) => page?.items ?? []).filter((item) => item.alias !== undefined)
  return [...new Map(machines.map((machine) => [machine.id, machine])).values()]
}

/**
 * A cached row to show for `id` until GET /v1/machines/{id} answers. A row from another workspace's list carries no
 * exit_workspaces, so it must not say the machine is an exit node in this workspace.
 */
export function machinePlaceholder(client: QueryClient, workspace: string, id: string): Machine | undefined {
  const active = workspace ? loadedMachines(client, workspace).find((machine) => machine.id === id) : undefined
  if (active) return active
  const other = loadedMachines(client).find((machine) => machine.id === id)
  return other ? { ...other, exit_node_offered: other.exit_workspaces?.includes(workspace) ?? false } : undefined
}

/** One machine, shown at once when any list in this browser already has it. */
export function useMachine(id: string | null | undefined) {
  const client = useQueryClient()
  const workspace = useWorkspaceId()
  return useApiQuery({
    ...machineQuery(id ?? ""),
    enabled: Boolean(id),
    placeholderData: () => (id ? machinePlaceholder(client, workspace, id) : undefined),
  })
}

/** A team as `GET /v1/teams/{team_id}` returns it. */
export type Team = Data<"/v1/teams/{team_id}">

export type RunningCounts = Omit<Data<"/v1/machines/running-counts">["items"][number], "machine_id">

/** One page of a list with page numbers, or its last page when rows left and `page` is past the end. */
export async function offsetPage<T>(
  path: string,
  page: number,
  signal?: AbortSignal,
  size = listPageSize,
): Promise<OffsetPage<T>> {
  for (;;) {
    const answer = await api<{ items: T[]; pagination: { total: number } }>(pagePath(path, page, size), { signal })
    const { total } = answer.pagination
    if (answer.items.length || page === 1 || !total) return { items: answer.items, total, page }
    page = Math.min(page - 1, Math.ceil(total / size))
  }
}

/** Every row of a list, page after page (packages/ui/lib/all-items.ts). */
export const allPages = <T>(path: string, params: Record<string, string> = {}, signal?: AbortSignal) =>
  allItems<T>((at) => api<ServerPage<T>>(`${path}?${new URLSearchParams({ ...params, ...at })}`, { signal }))

/**
 * What each machine is running: open terminal sessions, active tunnels, from
 * the server's per-machine counts (one computation serves every tab, at most 10 s old). Machines
 * running nothing are left out; when the server stopped short (`truncated`), a machine it left out
 * is unknown rather than idle.
 */
export const runningQuery = (workspace: string) =>
  queryOptions({
    queryKey: ["running", workspace],
    queryFn: async ({ signal }) => {
      const data = await api<Data<"/v1/machines/running-counts">>(
        `machines/running-counts?${new URLSearchParams({ workspace })}`,
        { signal },
      )
      const counts = new Map(
        data.items.map(({ machine_id, terminals, tunnels }) => [machine_id, { terminals, tunnels }]),
      )
      return { counts, truncated: data.truncated }
    },
    refetchInterval: 30_000,
  })

export function useRunning() {
  const workspace = useWorkspace()
  return useApiQuery({ ...runningQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
}
