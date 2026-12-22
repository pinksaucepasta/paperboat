"use client"

import { infiniteQueryOptions, queryOptions } from "@tanstack/react-query"
import { traceFrom, type ServerTrace } from "@/lib/error-reference"
import { ApiError, checked, confirmSession, currentPage, idempotencyKey, send, type Data, type Schemas } from "@/lib/api"
import { keepWithinWorkspace, queryKeys } from "@/lib/query-keys"

// Workspace policy and API tokens: types from the OpenAPI document; contract: shared/policy/README.md "HTTP API".

export type PolicyNames = Schemas["PolicyNames"]
export type Policy = Schemas["PolicyView"]
export type CanEdit = Policy["can_edit"]
export type PolicyProblem = Schemas["PolicyProblem"]
/** `ports` is private_access only, e.g. "22,80,443,1024-65535". */
export type AccessChange = Schemas["PolicyChange"]
export type Validation = Schemas["PolicyValidation"]
/** `key_delivered: false`: env_read is allowed but no key holder has delivered the team ENV key yet. */
export type Decision = Schemas["PolicyDecision"]
export type Explanation = Schemas["PolicyExplanation"]
/** `author` is `user:<email>`; absent for versions nobody saved (the first one, written by Paperboat). */
export type PolicyVersion = Schemas["PolicyVersion"]

export type ScopeEntry = Schemas["ApiTokenScopeEntry"]
export type APIToken = Schemas["ApiToken"]

/** A policy error with the server's `details` (the error list, or the access changes to confirm). */
export class PolicyError extends ApiError {
  constructor(
    status: number,
    code: string,
    message: string,
    readonly details: { errors?: PolicyProblem[]; access_changes?: AccessChange[]; confirm?: string },
    trace?: ServerTrace,
  ) {
    super(status, code, message, undefined, undefined, trace)
  }
}

/** The server answers 404 (or 401 for an unknown path, NOTES.md) until the policy API is deployed. */
export const notOnServer = "policy_unavailable"

const sentences: Record<string, string> = {
  [notOnServer]: "Access policy isn't available on this server yet.",
  policy_version_conflict: "Someone saved the policy after you opened it.",
  policy_edit_forbidden: "You can change access only for your own machines.",
  policy_read_forbidden: "Only owners, admins and auditors can see the policy.",
  policy_explain_forbidden: "Only owners and admins can test someone else's access.",
  api_token_name_taken: "You already have a token with this name.",
  forbidden: "You don't have permission to do this.",
}

async function call<T>(step: string, path: string, init?: RequestInit & { json?: unknown }): Promise<T> {
  const { json, ...rest } = init ?? {}
  const here = currentPage()
  const response = await send(`/api/v1/${path}`, {
    ...rest,
    ...(json !== undefined && { body: JSON.stringify(json) }),
    headers: {
      accept: "application/json",
      ...(json !== undefined && { "content-type": "application/json" }),
      ...(rest.method && rest.method !== "GET" && { "idempotency-key": idempotencyKey() }),
    },
  })
  // A 401 with a valid session is the policy API's own refusal, read below like any error.
  if (response.status === 401) await confirmSession(here)
  const body = (await response.json().catch(() => null)) as {
    data?: T
    error?: {
      code?: string
      message?: string
      details?: PolicyError["details"]
      support_reference?: string
      request_id?: string
    }
  } | null
  if (response.ok && body?.data !== undefined) return checked(rest.method, path, body.data, response)
  const unknownPath = response.status === 401 || (response.status === 404 && !body?.error?.code)
  const code = unknownPath || response.status === 404 ? notOnServer : (body?.error?.code ?? "unavailable")
  const message = sentences[code] ?? body?.error?.message ?? (response.status === 403 ? sentences.forbidden : undefined)
  throw new PolicyError(
    response.status,
    code,
    message ?? `${step} failed: Paperboat is temporarily unavailable. Try again.`,
    body?.error?.details ?? {},
    traceFrom(response, body?.error),
  )
}

const ws = (workspace: string) => `workspaces/${encodeURIComponent(workspace)}`

export const policyQuery = (workspace: string) =>
  queryOptions({
    queryKey: ["policy", workspace],
    queryFn: ({ signal }) => call<Policy>("Loading the policy", `${ws(workspace)}/policy`, { signal }),
    enabled: Boolean(workspace),
    retry: (count, error) => !(error instanceof ApiError && error.status >= 400 && error.status < 500) && count < 2,
  })

/** Machine tags in the console (the tag API, server 2026.10.23.44). */
export const tagsLive = true

export type WorkspaceTags = Schemas["WorkspaceTags"]

/** The workspace's tags (`tag:<name>`) and the machines carrying each; the policy file is their store. */
export const tagsQuery = (workspace: string) =>
  queryOptions({
    queryKey: queryKeys.tags(workspace),
    queryFn: ({ signal }) => call<WorkspaceTags>("Loading tags", `${ws(workspace)}/tags`, { signal }),
    enabled: tagsLive && Boolean(workspace),
  })

/**
 * Sets one machine's tags (new tags are created; a tag left without machines is dropped unless a
 * rule uses it). Like a policy save: 412 lists the access it changes, to confirm; 409 means reload.
 */
export function setMachineTags(
  workspace: string,
  machineId: string,
  tags: string[],
  expected: number,
  confirm?: string,
) {
  return call<Schemas["MachineTagsView"]>(
    "Saving tags",
    `${ws(workspace)}/machines/${encodeURIComponent(machineId)}/tags`,
    { method: "PUT", json: { tags, expected_version: expected, ...(confirm && { confirm }) } },
  )
}

/** `tag:<name>` names: lowercase letters, digits, . _ -; 1–63 characters, starting with a letter or digit. */
export const tagNamePattern = /^tag:[a-z0-9][a-z0-9._-]{0,62}$/

export const policyVersionQuery = (workspace: string, version: number) =>
  queryOptions({
    queryKey: ["policy", workspace, "version", version],
    queryFn: ({ signal }) =>
      call<Policy>("Loading the version", `${ws(workspace)}/policy?version=${version}`, { signal }),
    staleTime: Infinity,
  })

/** A policy's saved versions, newest first, one server page at a time (load more until the server's total). */
export const policyVersionsQuery = (workspace: string) =>
  infiniteQueryOptions({
    queryKey: ["policy", workspace, "versions"],
    queryFn: async ({ pageParam, signal }) => {
      const query = new URLSearchParams({ limit: "50", ...(pageParam && { cursor: pageParam }) })
      return call<Schemas["PolicyVersionsPage"]>(
        "Loading the history",
        `${ws(workspace)}/policy/versions?${query}`,
        { signal },
      )
    },
    initialPageParam: "",
    getNextPageParam: (page) => page.next_cursor || undefined,
    enabled: Boolean(workspace),
  })

export function validatePolicy(workspace: string, policy: string, signal?: AbortSignal) {
  return call<Validation>("Checking the policy", `${ws(workspace)}/policy/validate`, {
    method: "POST",
    json: { policy },
    signal,
  })
}

export function savePolicy(
  workspace: string,
  fields: { policy: string; expected_version: number; message?: string; confirm?: string },
) {
  return call<Policy>("Saving the policy", `${ws(workspace)}/policy`, { method: "PUT", json: fields })
}

export function restorePolicy(
  workspace: string,
  fields: { version: number; expected_version: number; message?: string; confirm?: string },
) {
  return call<Policy>("Restoring the version", `${ws(workspace)}/policy/restore`, { method: "POST", json: fields })
}

export function explainPolicy(
  workspace: string,
  fields: { policy?: string; src?: string; dst?: string; action?: string; port?: number; api_token?: string; recipe?: string },
) {
  return call<Explanation>("Testing access", `${ws(workspace)}/policy/explain`, { method: "POST", json: fields })
}

/** Whether the server refused the policy because this member may not see it (they see what they reach instead). */
export const policyHidden = (error: unknown) => error instanceof PolicyError && error.code === "policy_read_forbidden"

/** What the signed-in person can do in the workspace. */
export const myAccessQuery = (workspace: string) =>
  queryOptions({
    queryKey: ["policy", workspace, "mine"],
    queryFn: async () => (await explainPolicy(workspace, {})).what_can ?? [],
    enabled: Boolean(workspace),
  })

/** The names of the machines among them, as an API token's scope takes them. */
export const reachableMachines = (access: Schemas["PolicyAccess"][]) => [
  ...new Set(access.flatMap(({ target }) => (target.startsWith("machine:") ? [target.slice("machine:".length)] : []))),
]

/** One row per target, in the server's order: `machine:db` → db, a service or tunnel keeps its kind. */
export function reachableTargets(access: Schemas["PolicyAccess"][]) {
  const rows = new Map<string, { action: string; ports?: string }[]>()
  for (const { target, action, ports } of access) {
    const name = target === "env:team" ? "Team ENV" : target.replace(/^machine:/, "").replace(/^(service|preview|tunnel):/, (_, kind) => `${kind} `)
    const actions = rows.get(name) ?? []
    if (!actions.some((entry) => entry.action === action)) actions.push({ action, ports })
    rows.set(name, actions)
  }
  return [...rows].map(([target, actions]) => ({ target, actions }))
}

/**
 * A workspace's API tokens in one `state` (live, or revoked and expired), newest first, one server page at
 * a time (load more until the server's total). Every page also carries both states' totals.
 */
export const apiTokensQuery = (workspace: string, state: "active" | "ended", q = "", enabled = true) =>
  infiniteQueryOptions({
    queryKey: queryKeys.apiTokens(workspace, state, q),
    queryFn: async ({ pageParam, signal }) => {
      const query = new URLSearchParams({ limit: "50", state, ...(q && { q }), ...(pageParam && { cursor: pageParam }) })
      return call<Data<"/v1/workspaces/{ws}/api-tokens">>(
        "Loading API tokens",
        `${ws(workspace)}/api-tokens?${query}`,
        { signal },
      )
    },
    initialPageParam: "",
    getNextPageParam: (page) => page.next_cursor || undefined,
    enabled: Boolean(workspace) && enabled,
    placeholderData: keepWithinWorkspace(workspace),
    retry: (count, error) => !(error instanceof ApiError && error.status >= 400 && error.status < 500) && count < 2,
  })

export function createApiToken(
  workspace: string,
  fields: { name: string; expires_in_days: number; scope?: ScopeEntry[] },
) {
  return call<Data<"/v1/workspaces/{ws}/api-tokens", "post">>("Creating the token", `${ws(workspace)}/api-tokens`, {
    method: "POST",
    json: fields,
  })
}

export function revokeApiToken(workspace: string, id: string) {
  return call<Data<"/v1/workspaces/{ws}/api-tokens/{id}", "delete">>("Revoking the token", `${ws(workspace)}/api-tokens/${encodeURIComponent(id)}`, {
    method: "DELETE",
  })
}

/** Machine actions in the order the console lists them; `*` is all of them. */
export const machineActions = [
  "terminal",
  "exec",
  "managed_ssh",
  "files",
  "preview_manage",
  "tunnel_manage",
  "private_access",
  "inspect",
  "replay",
] as const

export const actionLabels: Record<string, string> = {
  "*": "Everything",
  terminal: "Terminal",
  exec: "Run commands",
  managed_ssh: "SSH, SCP and SFTP",
  files: "Files",
  preview_manage: "Previews",
  tunnel_manage: "Tunnels",
  private_access: "Private access",
  inspect: "Inspect requests",
  replay: "Replay requests",
  env_read: "Read team ENV",
  env_write: "Change team ENV",
  record: "Terminal sessions recorded",
  recording_view: "Replay recordings",
}

export const reasonLabels: Record<string, string> = {
  owner: "The machine's owner always has access",
  rule: "Allowed by a rule",
  denied_by_rule: "Denied by a rule",
  no_rule: "No rule allows it",
  port_not_allowed: "The rule does not cover this port",
  private_access_off: "Private access is off for this team",
  outside_token_scope: "Outside the API token's scope",
  outside_recipe_reach: "Outside the recipe’s reach",
}

export const guardrailLabels: Record<string, string> = {
  team_suspended: "The team is suspended",
  membership_inactive: "The member is not active in this workspace",
  machine_not_in_workspace: "The machine is not in this workspace",
  team_not_entitled: "The team's plan does not include this",
  machine_service_off: "The service is switched off on the machine",
}

/** Tag and group names: lowercase letters, digits, `.`, `_` and `-`, up to 63. API token names too. */
export const namePattern = /^[a-z0-9][a-z0-9._-]{0,62}$/

// ---- The file, read in the browser (HuJSON: comments and trailing commas) ----

export type PolicyRule = {
  src: string[]
  dst: string[]
  allow?: string[]
  deny?: string[]
  ports?: (number | string)[]
  note?: string
}

export type DefaultAccess = Record<"previews" | "tunnels", "public" | "private" | "team">

export type PolicyFile = {
  allow_private_access?: boolean
  /** Who can open a new preview or tunnel when nobody chooses; what is unset is public. */
  default_access?: Partial<DefaultAccess>
  groups?: Record<string, string[]>
  tags?: Record<string, string[]>
  rules?: PolicyRule[]
  tests?: unknown[]
}

/** Removes comments and trailing commas, leaving strings alone, so `JSON.parse` reads HuJSON. */
export function standardize(text: string): string {
  let out = ""
  for (let i = 0; i < text.length; i++) {
    const c = text[i]
    if (c === '"') {
      const start = i
      for (i++; i < text.length && text[i] !== '"'; i++) if (text[i] === "\\") i++
      out += text.slice(start, i + 1)
    } else if (c === "/" && text[i + 1] === "/") {
      while (i < text.length && text[i] !== "\n") i++
      out += "\n"
    } else if (c === "/" && text[i + 1] === "*") {
      const end = text.indexOf("*/", i + 2)
      i = end < 0 ? text.length : end + 1
    } else if (c === "," && /^\s*[}\]]/.test(text.slice(i + 1))) {
      continue
    } else out += c
  }
  return out
}

export function hasComments(text: string): boolean {
  return standardize(text).replace(/\s+/g, "") !== stripCommasOnly(text).replace(/\s+/g, "")
}

function stripCommasOnly(text: string) {
  return text.replace(/,(\s*[}\]])/g, "$1")
}

/** The parsed file, or undefined while it does not parse (the editor shows the server's errors). */
export function parsePolicy(text: string): PolicyFile | undefined {
  try {
    const value = JSON.parse(standardize(text)) as unknown
    return value && typeof value === "object" && !Array.isArray(value) ? (value as PolicyFile) : undefined
  } catch {
    return undefined
  }
}

/** Where the file's top-level object and its `key` value start and end, skipping comments and strings. */
function topLevel(text: string, key: string) {
  let depth = 0
  let object = -1
  let value: [number, number] | undefined
  let start = -1
  for (let i = 0; i < text.length; i++) {
    const c = text[i]
    if (c === '"') {
      const from = i
      for (i++; i < text.length && text[i] !== '"'; i++) if (text[i] === "\\") i++
      if (depth === 1 && start < 0 && text.slice(from + 1, i) === key) start = from
    } else if (c === "/" && text[i + 1] === "/") {
      while (i < text.length && text[i] !== "\n") i++
    } else if (c === "/" && text[i + 1] === "*") {
      const end = text.indexOf("*/", i + 2)
      i = end < 0 ? text.length : end + 1
    } else if (c === "{" || c === "[") {
      if (depth++ === 0) object = i
    } else if (c === "}" || c === "]") {
      if (--depth === 1 && start >= 0 && !value) value = [start, i + 1]
    }
  }
  return { object, value }
}

/**
 * The file with this default access for new links, leaving the rest of its text and comments alone. Undefined when the
 * file does not parse, or would not say so afterwards.
 */
export function setDefaultAccess(text: string, kind: keyof DefaultAccess, mode: DefaultAccess[typeof kind]) {
  const file = parsePolicy(text)
  if (!file) return undefined
  const next = { ...file.default_access, [kind]: mode }
  const entry = `"default_access": { ${Object.entries(next)
    .map(([name, value]) => `"${name}": "${value}"`)
    .join(", ")} }`
  const { object, value } = topLevel(text, "default_access")
  const out = value
    ? text.slice(0, value[0]) + entry + text.slice(value[1])
    : `${text.slice(0, object + 1)}\n  ${entry}${Object.keys(file).length ? "," : "\n"}${text.slice(object + 1)}`
  return JSON.stringify(parsePolicy(out)?.default_access) === JSON.stringify(next) ? out : undefined
}

/** A line diff (longest common subsequence), for comparing policy versions. Sizes are bounded by the file limit. */
export function lineDiff(before: string, after: string): { kind: " " | "-" | "+"; text: string }[] {
  const a = before.split("\n")
  const b = after.split("\n")
  const table = Array.from({ length: a.length + 1 }, () => new Uint32Array(b.length + 1))
  for (let i = a.length - 1; i >= 0; i--)
    for (let j = b.length - 1; j >= 0; j--)
      table[i][j] = a[i] === b[j] ? table[i + 1][j + 1] + 1 : Math.max(table[i + 1][j], table[i][j + 1])
  const out: { kind: " " | "-" | "+"; text: string }[] = []
  let i = 0
  let j = 0
  while (i < a.length || j < b.length) {
    if (i < a.length && j < b.length && a[i] === b[j]) {
      out.push({ kind: " ", text: a[i] })
      i++
      j++
    } else if (j < b.length && (i === a.length || table[i][j + 1] >= table[i + 1][j]))
      out.push({ kind: "+", text: b[j++] })
    else out.push({ kind: "-", text: a[i++] })
  }
  return out
}

/** " by <who>" for the policy's last save; empty when the server saved it. */
export function savedBy(policy: Policy) {
  if (!policy.updated_by) return ""
  const who = policy.updated_by.replace(/^user:/, "")
  return ` by ${who}${policy.updated_with_api_token ? ` with API token ${policy.updated_with_api_token}` : ""}${policy.updated_with_recipe ? ` with recipe ${policy.updated_with_recipe}` : ""}`
}

/** Shown wherever the signed-in member may look but not change the policy. */
export function readOnlyNote(policy: Policy) {
  if (policy.can_edit === "all") return null
  return policy.can_edit === "own_machines"
    ? "You can change access only for your own machines, from the Team page."
    : "Only owners and admins can change access."
}

/** What a `config_sync` rule's errors mean, in plain words, by the server's error code. */
export const configSyncProblems: Record<string, string> = {
  required: "Add a target.",
  unknown_target: "Use machine:* or a tag this policy defines.",
  invalid_repository: "Use a Git URL (https://, ssh://, user@host:path) or an absolute path.",
  invalid_branch: "Not a valid Git branch name.",
}
