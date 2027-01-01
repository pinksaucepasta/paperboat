"use client"

import { infiniteQueryOptions } from "@tanstack/react-query"
import { api, type Data, type Schemas } from "@/lib/api"
import { capital } from "@/lib/format"
import { mcpPhrase, mcpSaid } from "@/lib/mcp-agents"
import { queryKeys } from "@/lib/query-keys"
import {
  activityAreas,
  activityParams,
  logPageSize,
  logRanges,
  logViews,
  protocols,
  type ActivityArea,
  type LogFilters,
  type LogRange,
  type LogScope,
  type LogView,
  type Protocol,
} from "@/lib/logs-params"

/*
 * Logs: the workspace's activity (audit events, `GET /v1/activity`) and network connections (flow logs,
 * `GET /v1/flows`) in one place, sharing one filter bar, export and streaming.
 */

export type ActivityEvent = Schemas["ActivityEvent"]

export type Flow = Schemas["Flow"]
export type FlowPage = Schemas["FlowPage"]

const rangeMs: Record<"day" | "week" | "month", number> = { day: 86_400_000, week: 604_800_000, month: 2_592_000_000 }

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
    connection: params.get("connection") ?? "",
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
    connection: filters.connection,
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
  connection: "",
  q: "",
  protocol: "all",
})

/** The time window a range means at `now` (fixed when chosen, so the list doesn't refetch as time passes). */
export function rangeWindow(filters: LogFilters, now: number): { since?: string; until?: string } {
  if (filters.range === "custom") return { since: filters.since || undefined, until: filters.until || undefined }
  if (filters.range === "all" || !now) return {}
  return { since: new Date(now - rangeMs[filters.range]).toISOString() }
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
export function exportHref(scope: LogScope, format: "csv" | "jsonl") {
  const network = scope.filters.view === "network"
  const params = network ? flowParams(scope) : activityParams(scope)
  params.set("format", format)
  return `/api/v1/${network ? "flows" : "activity"}/export?${params}`
}

/** Refresh only while on the first page and no row drawer is open, so rows never shift under someone reading. */
export const logPoll = (pages: number | undefined, readingRow = false) =>
  readingRow || (pages ?? 0) > 1 ? false : 15_000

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
    refetchInterval: (query) => logPoll(query.state.data?.pages.length),
    refetchOnWindowFocus: (query) => (query.state.data?.pages.length ?? 0) <= 1,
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
    refetchInterval: (query) => logPoll(query.state.data?.pages.length),
    refetchOnWindowFocus: (query) => (query.state.data?.pages.length ?? 0) <= 1,
    retry: 1,
  })

/** Who did it, in words. */
export function actorName(event: ActivityEvent, meId?: string, memberNames?: ReadonlyMap<string, string>) {
  const { actor } = event
  if (actor.kind === "system") return event.action === "recording.share_opened" ? "Someone with the link" : "Paperboat"
  if (actor.kind === "directory") return "Directory sync"
  if (actor.kind === "operator") return "Paperboat"
  if (actor.kind === "deleted_user") return "Deleted user"
  if (actor.kind === "machine") return actor.display_name || "A machine"
  const person = actor.id === meId ? "You" : (memberNames?.get(actor.id) ?? actor.display_name ?? actor.email)
  if (actor.kind === "api_token") return person ? `${person} (API token)` : "API token"
  if (actor.kind === "setup_link") return person ? `Setup link made by ${person}` : "Setup link"
  if (actor.kind === "recipe") return person ? `${person} (recipe)` : "Recipe"
  if (actor.kind === "agent") return person ? `${person} (AI agent)` : "AI agent"
  return person ?? "Unknown user"
}

/** A setting's value in words. */
function settingValue(value: unknown) {
  if (value === null || value === undefined || value === "") return "none"
  if (typeof value === "boolean") return value ? "on" : "off"
  return typeof value === "object" ? JSON.stringify(value) : String(value)
}

/** What an event changed: "Role", "member to admin". Repeated fields are numbered ("Rule 1", "Rule 2"). */
export const changeLines = (event: ActivityEvent) => {
  const changes = event.changes ?? []
  const totals = new Map<string, number>()
  for (const change of changes) totals.set(change.field, (totals.get(change.field) ?? 0) + 1)
  const seen = new Map<string, number>()
  return changes.map((change): [string, string] => {
    const field = change.field.replaceAll("_", " ")
    const label = field.charAt(0).toUpperCase() + field.slice(1)
    const value = `${settingValue(change.before)} to ${settingValue(change.after)}`
    if ((totals.get(change.field) ?? 0) === 1) return [label, value]
    const n = (seen.get(change.field) ?? 0) + 1
    seen.set(change.field, n)
    return [`${label} ${n}`, value]
  })
}

/** The event's own words, starting with a capital. */
export const eventPhrase = (event: ActivityEvent) => {
  const phrase = mcpPhrase(event) ?? event.phrase
  return phrase.charAt(0).toUpperCase() + phrase.slice(1)
}

/*
 * An event as one sentence. The server's phrase is its middle ("<actor> <phrase> <target>"); here it is ended with
 * what it happened to, also when that has no name (any more).
 */

/** A phrase that is no sentence without an object: "changed join-code access to", not "signed in". */
const waits = (phrase: string) =>
  /\b(to|on|of|for|from|in|with|into|by|installing|removing|update|disconnected|revoked)$|:$/i.test(phrase) &&
  !/\bsign(ed)? (in|out)$/i.test(phrase)

const machineKinds = [
  "machine",
  "user_machine",
  "environment",
  "machine_access",
  "machine_ssh_target",
  "machine_ssh_host_key_set",
  "config_environment",
]
const teamKinds = ["team", "billing_workspace"]

/** What stands for a target that has no name. */
const unnamed: Record<string, string> = {
  terminal_session: "a terminal",
  tunnel: "a tunnel",
  recording: "a recording",
  recipe: "a recipe",
  team: "the team",
  billing_workspace: "the workspace",
  user: "a deleted user",
  account: "a deleted account",
  domain_binding: "a domain",
  workspace_domain: "a domain",
  config_repository: "a repository",
  selfhost_installation: "a node",
  personal_recording: "your account",
  personal_inbox: "your account",
  personal_bucket: "your account",
}

/** An event's words and what they are about: `lead` joins the two ("in Acme"), `named` says it is the target's name. */
export function eventParts(event: ActivityEvent) {
  const agent = mcpPhrase(event) !== undefined // an agent's phrase is whole already
  const words = eventPhrase(event)
  const open = !agent && waits(words)
  const { target, actor, machine, action } = event
  const kind = target?.kind ?? ""
  const name = targetLabel(target)
  // What someone did to their own account needs no name: it is theirs, unless the sentence waits for it.
  if (name && (open || target.id !== actor.id)) {
    const lead = open
      ? ""
      : teamKinds.includes(kind) && !/\bteam$/.test(words)
        ? "in"
        : machineKinds.includes(kind) && !/\bmachine$/.test(words)
          ? "on"
          : ""
    return { phrase: words, object: { lead, name, named: true } }
  }
  // "Added the domain" with no name left is "Added a domain".
  if (!open || words.endsWith(":"))
    return {
      phrase: words
        .replace(/:$/, "")
        .replace(/\bthe (?=(domain|tunnel|machine|recipe|node|self-hosted server|config repository)$)/, "a "),
    }
  const recorded = action.startsWith("recording.") && /\b(from|on)$/.test(words)
  const stand =
    (machine && (machineKinds.includes(kind) || recorded) && machine.name) ||
    (recorded || machineKinds.includes(kind) ? "a machine" : (unnamed[kind] ?? "something"))
  return { phrase: words, object: { lead: "", name: stand, named: false } }
}

/** "Changed join-code access to build on homelab". */
export function eventSentence(event: ActivityEvent) {
  const { phrase, object } = eventParts(event)
  const machine = event.machine?.name
  const on = object && machine && machine !== object.name && !machineKinds.includes(event.target?.kind ?? "")
  return [phrase, object?.lead, object?.name, on && `on ${machine}`].filter(Boolean).join(" ")
}

/** A connection as a title: "SSH to homelab", "Private TCP to 5432 on homelab". */
export function flowTitle({ protocol, destination: { machine_name, target } }: Flow) {
  const machine = machine_name || "a removed machine"
  return `${protocolText(protocol)} to ${target ? `${target} on ${machine}` : machine}`
}

/** How a target reads: the person's name when known, with their email in parentheses in details. */
export function targetLabel(target: ActivityEvent["target"] | undefined, withSecondary = false): string {
  if (!target) return ""
  const primary = target.display_name || target.name || ""
  if (withSecondary && target.display_name && target.name) return `${target.display_name} (${target.name})`
  return primary
}

/** Where a target opens in the console, when it has a page. */
export function targetHref(target: ActivityEvent["target"] | undefined): string | undefined {
  if (!target?.id) return
  const id = encodeURIComponent(target.id)
  switch (target.kind) {
    case "machine":
    case "machine_ssh_target":
      return `/machines/${id}`
    case "terminal_session":
      return `/terminals/${id}`
    case "recording":
      return `/recordings/${id}`
    case "tunnel":
      return `/tunnels/${id}`
    case "domain":
    case "domain_binding":
      return "/network/domains#domains"
    case "environment":
    case "environment_manifest":
      return "/environment"
    case "environment_vault":
      return `/environment/vaults/${id}`
    case "config_repository":
      return "/config"
    case "recipe":
      return `/recipes/${id}`
    case "billing_workspace":
      return "/billing"
    case "account":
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
  team_sso_required: "Needs company sign-in",
  not_found: "Not found",
  header_invalid: "Malformed request",
  deadline_passed: "Request expired",
  credential: "Credential not accepted",
  scope: "Not allowed by the grant",
  unavailable: "Machine unavailable",
  login_not_allowed: "Login not allowed",
  revoked: "Access revoked",
  port_not_allowed: "Port not allowed by the access policy",
  private_access_off: "Private access is off for the team",
  outside_token_scope: "Outside the API token's scope",
  outside_recipe_reach: "Outside the recipe's reach",
  toolset_not_granted: "Not in its permissions",
  toolset_not_hosted: "Only with pb on your computer",
  too_many_calls: "Too many calls at once",
}

/** A refusal reason in words; a code this console doesn't know reads as words too, not as the code. */
export function reasonText(code: string | undefined) {
  if (!code) return ""
  const text = reasons[code] ?? code.replaceAll(/[._]/g, " ")
  return text.charAt(0).toUpperCase() + text.slice(1)
}

export const protocolText = (protocol: string) => protocols[oneOf<Protocol>(protocols, protocol, "unknown")]

/** How a connection travelled. */
export function pathText(path: Flow["path"]) {
  const modes: Record<Flow["path"]["mode"], string> = {
    direct: "Direct",
    relay: "Relay",
    edge: "Edge",
    server: "Refused by the server",
  }
  const mode = modes[path.mode]
  return path.node_name && (path.mode === "relay" || path.mode === "edge") ? `${mode} via ${path.node_name}` : mode
}

/** An event's details as label–value lines; nested values as JSON. An agent's only where its phrase doesn't say them. */
export const detailLines = ({ action, details = {} }: Pick<ActivityEvent, "action" | "details">) =>
  Object.entries(details)
    .filter(([key]) => !action.startsWith("agent.") || !mcpSaid.includes(key))
    .map(
      ([key, value]) =>
        [capital(key.replaceAll("_", " ")), typeof value === "string" ? value : JSON.stringify(value)] as const,
    )
