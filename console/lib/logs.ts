"use client"

import { infiniteQueryOptions } from "@tanstack/react-query"
import { api, type Data, type Schemas } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"

/*
 * Logs: the workspace's activity (audit events, `GET /v1/activity`) and network connections (flow logs,
 * `GET /v1/flows`) in one place, sharing one filter bar, export and streaming.
 */

export type ActivityEvent = Schemas["ActivityEvent"]

/**
 * One connection as `GET /v1/flows` returns it.
 * shortcut: written by hand from the L11 contract (DESIGN.md B5) until the flows API is in openapi.json; then use Schemas.
 */
export type Flow = {
  id: string
  started_at: string
  last_seen: string
  ended_at: string | null
  duration_ms: number
  open: boolean
  source: { account_id?: string; email?: string; machine_id?: string; machine_name?: string }
  destination: { machine_id: string; machine_name: string; target?: string }
  protocol: string
  path: { mode: string; node_id?: string }
  bytes_up: number
  bytes_down: number
  outcome: "allowed" | "denied"
  reason?: string
  count: number
  access_session_id?: string
}
export type FlowPage = { flows: Flow[]; next_cursor?: string; retention_days: number; dropped: number }

export const logViews = { activity: "Activity", network: "Network", streaming: "Streaming" } as const
export type LogView = keyof typeof logViews

/** The server's event areas (its catalog), in the order the menu lists them. */
export const activityAreas = {
  all: "All areas",
  account: "Account",
  machines: "Machines",
  sessions: "Sessions",
  network: "Network",
  files: "Files",
  environment: "Environment",
  team: "Team",
  billing: "Billing",
  support: "Support",
  other: "Other",
} as const
export type ActivityArea = keyof typeof activityAreas

/** What a connection was for (the server's `protocol`). */
export const protocols = {
  all: "All protocols",
  terminal: "Terminal",
  exec: "Command",
  ssh: "SSH",
  file_transfer: "File transfer",
  private_tcp: "Private TCP",
  private_http: "Private HTTP",
  inspector: "Inspector",
  recording: "Recording",
  config_compare: "Config sync",
  unknown: "Other",
} as const
export type Protocol = keyof typeof protocols

export const logRanges = {
  all: "Any time",
  day: "Last 24 hours",
  week: "Last 7 days",
  month: "Last 30 days",
  custom: "Custom",
} as const
export type LogRange = keyof typeof logRanges
const rangeMs: Record<"day" | "week" | "month", number> = { day: 86_400_000, week: 604_800_000, month: 2_592_000_000 }

/** Everything the Logs place keeps in its URL. Member, machine (`?machine=`), range and result carry over between views. */
export type LogFilters = {
  view: LogView
  /** Account id; "" is everyone. */
  member: string
  range: LogRange
  /** RFC 3339; only with range "custom". */
  since: string
  until: string
  denied: boolean
  /** Activity only. */
  area: ActivityArea
  action: string
  q: string
  /** Network only. */
  protocol: Protocol
}

export const defaultLogFilters: LogFilters = {
  view: "activity",
  member: "",
  range: "all",
  since: "",
  until: "",
  denied: false,
  area: "all",
  action: "",
  q: "",
  protocol: "all",
}

const oneOf = <T extends string>(set: Record<T, unknown>, value: string | null, fallback: T) =>
  value !== null && Object.hasOwn(set, value) ? (value as T) : fallback
const time = (value: string | null) => (value && !Number.isNaN(Date.parse(value)) ? value : "")

/** The filters in a URL; anything unknown reads as its default (the URL can say anything). */
export function readLogFilters(params: URLSearchParams): LogFilters {
  const range = oneOf<LogRange>(logRanges, params.get("range"), "all")
  return {
    view: oneOf<LogView>(logViews, params.get("view"), "activity"),
    member: params.get("member") ?? "",
    range,
    since: range === "custom" ? time(params.get("since")) : "",
    until: range === "custom" ? time(params.get("until")) : "",
    denied: params.get("result") === "denied",
    area: oneOf<ActivityArea>(activityAreas, params.get("area"), "all"),
    action: params.get("action") ?? "",
    q: params.get("q") ?? "",
    protocol: oneOf<Protocol>(protocols, params.get("protocol"), "all"),
  }
}

/** Writes `filters` into `params`: each key only when it differs from its default; other keys (`machine`) stay. */
export function writeLogFilters(filters: LogFilters, params: URLSearchParams) {
  const values: Record<string, string> = {
    view: filters.view === "activity" ? "" : filters.view,
    member: filters.member,
    range: filters.range === "all" ? "" : filters.range,
    since: filters.range === "custom" ? filters.since : "",
    until: filters.range === "custom" ? filters.until : "",
    result: filters.denied ? "denied" : "",
    area: filters.area === "all" ? "" : filters.area,
    action: filters.action,
    q: filters.q,
    protocol: filters.protocol === "all" ? "" : filters.protocol,
  }
  for (const [key, value] of Object.entries(values)) {
    if (value) params.set(key, value)
    else params.delete(key)
  }
}

/** Another view: the shared filters carry over, the view's own (area, action, search, protocol) reset. */
export const switchView = (filters: LogFilters, view: LogView): LogFilters => ({
  ...filters,
  view,
  area: "all",
  action: "",
  q: "",
  protocol: "all",
})

/** The time window a range means at `now` (fixed when chosen, so the list doesn't refetch as time passes). */
export function rangeWindow(filters: LogFilters, now: number): { since?: string; until?: string } {
  if (filters.range === "custom") return { since: filters.since || undefined, until: filters.until || undefined }
  if (filters.range === "all" || !now) return {}
  return { since: new Date(now - rangeMs[filters.range]).toISOString() }
}

/** What a list reads: the filters plus the workspace, the machine and the window resolved at a moment. */
export type LogScope = { workspace: string; machineId?: string | null; filters: LogFilters; since?: string; until?: string }

/** The query string of the activity list and its export. */
export function activityParams({ workspace, machineId, filters, since, until }: LogScope): URLSearchParams {
  const params = new URLSearchParams({ workspace })
  if (machineId) params.set("machine_id", machineId)
  if (filters.member) params.set("actor", filters.member)
  if (filters.area !== "all") params.set("area", filters.area)
  if (filters.action) params.set("action", filters.action)
  if (filters.q) params.set("q", filters.q)
  if (filters.denied) params.set("result", "denied")
  if (since) params.set("since", since)
  if (until) params.set("until", until)
  return params
}

/** The query string of the connections list and its export. */
export function flowParams({ workspace, machineId, filters, since, until }: LogScope): URLSearchParams {
  const params = new URLSearchParams({ workspace })
  if (machineId) params.set("machine_id", machineId)
  if (filters.member) params.set("src_account_id", filters.member)
  if (filters.protocol !== "all") params.set("consumer", filters.protocol)
  if (filters.denied) params.set("outcome", "denied")
  if (since) params.set("since", since)
  if (until) params.set("until", until)
  return params
}

/** The download address of the filtered log (team workspaces; owners, admins, auditors). */
export function exportHref(scope: LogScope, format: "csv" | "json") {
  const network = scope.filters.view === "network"
  const params = network ? flowParams(scope) : activityParams(scope)
  params.set("format", format)
  return `/api/v1/${network ? "flows" : "activity"}/export?${params}`
}

export const logPageSize = 50

export const activityQuery = (scope: LogScope) =>
  infiniteQueryOptions({
    queryKey: queryKeys.activity(activityParams(scope).toString()),
    queryFn: ({ pageParam, signal }) => {
      const params = activityParams(scope)
      params.set("limit", String(logPageSize))
      if (pageParam) params.set("cursor", pageParam)
      return api<Data<"/v1/activity">>(`activity?${params}`, { signal })
    },
    initialPageParam: "",
    getNextPageParam: (page) => page.next_cursor || undefined,
    retry: 1,
  })

export const flowsQuery = (scope: LogScope) =>
  infiniteQueryOptions({
    queryKey: ["flows", flowParams(scope).toString()],
    queryFn: ({ pageParam, signal }) => {
      const params = flowParams(scope)
      params.set("limit", String(logPageSize))
      if (pageParam) params.set("cursor", pageParam)
      return api<FlowPage>(`flows?${params}`, { signal })
    },
    initialPageParam: "",
    getNextPageParam: (page) => page.next_cursor || undefined,
    retry: 1,
  })

/** Who did it, in words. */
export function actorName(event: ActivityEvent, meId?: string, memberNames?: ReadonlyMap<string, string | undefined>) {
  const { actor } = event
  if (actor.kind === "user" && actor.id === meId) return "You"
  if (actor.kind === "system") return "Paperboat"
  if (actor.kind === "directory") return "Directory sync"
  if (actor.kind === "operator") return "Paperboat support"
  if (actor.kind === "deleted_user") return "Deleted user"
  const person = actor.email ?? memberNames?.get(actor.id)
  if (actor.kind === "api_token") return person ? `${person} (API token)` : "API token"
  if (actor.kind === "recipe") return person ? `${person} (recipe)` : "Recipe"
  return person ?? "Unknown user"
}

/** The event's own words, starting with a capital. */
export const eventPhrase = (event: ActivityEvent) => event.phrase.charAt(0).toUpperCase() + event.phrase.slice(1)

/** Where a target opens in the console, when it has a page. */
export function targetHref(target: ActivityEvent["target"] | undefined): string | undefined {
  if (!target?.id) return
  const id = encodeURIComponent(target.id)
  switch (target.kind) {
    case "machine":
      return `/machines/${id}`
    case "terminal_session":
      return `/terminals/${id}`
    case "recording":
      return `/recordings/${id}`
    case "tunnel":
      return `/tunnels/${id}`
    case "preview":
      return "/previews"
    case "domain":
      return "/network#domains"
    case "environment":
    case "environment_manifest":
      return "/environment"
    case "member":
    case "user":
      return "/team"
    case "policy":
      return "/access"
  }
}

/** Refusal codes from either log, in plain words. */
const reasons: Record<string, string> = {
  policy: "Blocked by the access policy",
  machine_not_in_workspace: "Machine is not in this workspace",
  team_sso_required: "Needs an SSO sign-in",
  not_found: "Not found",
  header_invalid: "Malformed request",
  deadline_passed: "Request expired",
  credential: "Credential not accepted",
  scope: "Not allowed by the grant",
  unavailable: "Machine unavailable",
  login_not_allowed: "Login not allowed",
  revoked: "Access revoked",
}

/** A refusal reason in words; a code this console doesn't know reads as words too, not as the code. */
export function reasonText(code: string | undefined) {
  if (!code) return ""
  const text = reasons[code] ?? code.replaceAll(/[._]/g, " ")
  return text.charAt(0).toUpperCase() + text.slice(1)
}

export const protocolText = (protocol: string) => protocols[oneOf<Protocol>(protocols, protocol, "unknown")]

/** How a connection travelled; "" when not known. */
export function pathText(path: Flow["path"]) {
  const mode = { direct: "Direct", relay: "Relay", edge: "Edge", server: "Refused by the server" }[path.mode]
  if (!mode) return ""
  return path.node_id && (path.mode === "relay" || path.mode === "edge") ? `${mode} via ${path.node_id}` : mode
}

/** An event's details as label–value lines; nested values as JSON. */
export const detailLines = (details: Record<string, unknown>) =>
  Object.entries(details).map(([key, value]) => [key, typeof value === "string" ? value : JSON.stringify(value)] as const)
