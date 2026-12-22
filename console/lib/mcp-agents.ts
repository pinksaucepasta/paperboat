"use client"

import { queryOptions } from "@tanstack/react-query"
import { api, idempotencyKey, type Data, type Schemas } from "@/lib/api"
import { queryKeys } from "@/lib/query-keys"

// Connected AI agents (hosted MCP clients) and the approvals they ask for: types from the OpenAPI document.

export type McpClient = Schemas["McpClient"]
export type McpApproval = Schemas["McpApproval"]

/** The signed-in person's connected agents; the server returns every active one, newest first. */
export const mcpClientsQuery = queryOptions({
  queryKey: queryKeys.mcpClients,
  queryFn: ({ signal }) => api<Data<"/v1/mcp-clients">>("mcp-clients", { signal }),
})

export const mcpApprovalQuery = (id: string) =>
  queryOptions({
    queryKey: queryKeys.mcpApproval(id),
    queryFn: ({ signal }) =>
      api<Data<"/v1/mcp-approvals/{id}">>(`mcp-approvals/${encodeURIComponent(id)}`, { signal }),
  })

const json = { "content-type": "application/json" }
const once = () => ({ "idempotency-key": idempotencyKey() })

/** Sets the toolsets this agent may change; an empty list makes it read only. */
export function setMcpClientToolsets(id: string, toolsets: string[]) {
  return api<Data<"/v1/mcp-clients/{id}", "patch">>(`mcp-clients/${encodeURIComponent(id)}`, {
    method: "PATCH",
    headers: { ...json, ...once() },
    body: JSON.stringify({ write_toolsets: toolsets }),
  })
}

export function disconnectMcpClient(id: string) {
  return api<Data<"/v1/mcp-clients/{id}", "delete">>(`mcp-clients/${encodeURIComponent(id)}`, {
    method: "DELETE",
    headers: once(),
  })
}

export function decideMcpApproval(id: string, decision: "approve" | "deny") {
  return api<Data<"/v1/mcp-approvals/{id}/approve", "post">>(`mcp-approvals/${encodeURIComponent(id)}/${decision}`, {
    method: "POST",
    headers: once(),
  })
}

/** The hosted MCP endpoint, from the server's own address (client configuration), never a built-in domain. */
export const mcpEndpoint = (apiBase: string) => `${apiBase.replace(/\/+$/, "")}/v1/mcp`

/** What an agent can be allowed beyond reading, in the order it is listed (the server's hostedToolsets). */
export const writeToolsets = [
  { id: "machines", title: "Machines", allows: "Keep machines awake or let them sleep. Renaming, offering an exit node and removing ask you each time." },
  { id: "tunnels", title: "Tunnels", allows: "Create private tunnels and pause tunnels. Opening one to other people, resuming, extending and deleting ask you each time." },
  { id: "previews", title: "Previews", allows: "Stop previews." },
  { id: "access", title: "Who can open links", allows: "Make a tunnel or preview private and take people off its list. Letting more people in asks you each time." },
  { id: "network", title: "Services and local devices", allows: "Find and wake devices on a machine's network, and unpublish services. Publishing one asks you each time." },
  { id: "sessions", title: "Terminal sessions", allows: "Close terminal sessions. It asks you each time." },
  { id: "team", title: "Teams", allows: "Invite people to your teams. It asks you each time." },
  { id: "account", title: "Activity and recipes", allows: "Read your activity, with who signed in from where, and your recipes. It changes nothing." },
] as const

export const toolsetTitle = (id: string) => writeToolsets.find((set) => set.id === id)?.title ?? id

/** The toolsets to list for one agent: the known ones, then any other the server says it holds. */
export const toolsetsFor = (client: Pick<McpClient, "write_toolsets">) => [
  ...writeToolsets.map((set) => ({ id: set.id as string, title: set.title, allows: set.allows as string })),
  ...client.write_toolsets
    .filter((id) => !writeToolsets.some((set) => set.id === id))
    .map((id) => ({ id, title: id, allows: `Use its ${id} tools that change things.` })),
]

/** What an agent may do, in one line: "Read only" or "Read, and: Machines, Tunnels". */
export const accessText = (client: Pick<McpClient, "write_toolsets">) =>
  client.write_toolsets.length ? `Read, and: ${client.write_toolsets.map(toolsetTitle).join(", ")}` : "Read only"

/** The toolsets `next` grants that `held` doesn't have yet: saving these asks for a confirmation. */
export const newlyGranted = (held: readonly string[], next: readonly string[]) => next.filter((id) => !held.includes(id))

/** `held` with `id` added or removed. Every other toolset stays as it is, including ones this console doesn't list. */
export const withToolset = (held: readonly string[], id: string, on: boolean) =>
  on ? (held.includes(id) ? [...held] : [...held, id]) : held.filter((entry) => entry !== id)

/** A client id as a person reads it: the host of a Client ID Metadata Document URL ("claude.ai"), otherwise the id itself. */
export function agentHost(clientId: string): string {
  try {
    const url = new URL(clientId)
    if (url.protocol === "https:" || url.protocol === "http:") return url.host
  } catch {
    // A registered client id, not a URL.
  }
  return clientId
}

/** What an agent is called: the name it gave, else its client id's host. The full id stays available beside it. */
export const agentName = (client: { client_id: string; client_name?: string | null }) =>
  client.client_name?.trim() || agentHost(client.client_id)

/** The name an agent gave with where it really is: any agent can call itself Claude. */
export const agentWithHost = (client: { client_id: string; client_name?: string | null }) => {
  const name = agentName(client)
  const host = agentHost(client.client_id)
  return name === host ? host : `${name} (${host})`
}

/** The call's arguments exactly as sent, indented; nothing dropped or shortened. */
export const argumentsText = (args: McpApproval["arguments"]) => JSON.stringify(args, null, 2)

/** The call's arguments as label–value rows: text as it is, anything else as indented JSON. Nothing is cut. */
export const argumentRows = (args: McpApproval["arguments"]) =>
  Object.entries(args).map(([key, value]) => ({
    key,
    value: typeof value === "string" ? value : JSON.stringify(value, null, 2),
  }))

const toolTitles: Record<string, string> = {
  overview: "Overview",
  machine_list: "List machines",
  machine_get: "Show a machine",
  machine_update: "Change a machine",
  machine_revoke: "Remove a machine",
  session_list: "List terminal sessions",
  session_close: "Close a terminal session",
  session_read: "Read a terminal",
  session_type: "Type into a terminal",
  session_open: "Open a terminal",
  tunnel_list: "List tunnels",
  tunnel_get: "Show a tunnel",
  tunnel_create: "Create a tunnel",
  tunnel_update: "Change a tunnel",
  tunnel_delete: "Delete a tunnel",
  preview_list: "List previews",
  preview_stop: "Stop a preview",
  preview_create: "Share a local app",
  access_get: "Show who can open a link",
  access_set: "Change who can open a link",
  service_list: "List services",
  service_publish: "Publish a service",
  service_unpublish: "Unpublish a service",
  service_wake: "Wake a device",
  lan_discover: "Find local devices",
  team_get: "Show a team",
  team_invite: "Invite someone to a team",
  policy_get: "Show the access policy",
  policy_explain: "Explain access",
  activity: "Show activity",
  recipe_list: "List recipes",
  exec: "Run a command",
  exec_continue: "Continue a command",
  file_read: "Read a file",
  file_write: "Write a file",
  file_edit: "Edit a file",
  file_send: "Send files",
  exit_node_use: "Use an exit node",
  diagnose: "Find what is wrong",
  env_names: "List ENV names",
}

/** A tool in plain words; a tool this console doesn't know reads as its name with spaces. */
export function toolTitle(name: string) {
  const known = toolTitles[name]
  if (known) return known
  const words = name.replaceAll(/[._-]+/g, " ").trim()
  return words.charAt(0).toUpperCase() + words.slice(1)
}

const sentences = {
  pending: "",
  approved: "Approved. Tell the agent to try again; it can run this call once.",
  denied: "Denied. The agent can't run this call.",
  expired: "This approval expired. Ask the agent to try again for a new one.",
  used: "Approved, and the agent has already run it once.",
} satisfies Record<McpApproval["state"], string>

/** What a finished approval says; empty while it still waits for a decision. */
export const approvalStateText = (state: McpApproval["state"]) => sentences[state]

// --- Activity: events the server files under the "agents" area (connects, grants, approvals, tool calls) ---

const outcomes: Record<string, string> = { ok: "succeeded", error: "failed", denied: "denied", timeout: "timed out" }

const text = (value: unknown) => (typeof value === "string" && value ? value : undefined)
const list = (value: unknown) =>
  Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === "string") : []
const joined = (ids: string[]) => ids.map(toolsetTitle).join(", ")

/**
 * An agent event in words for the Logs list: who (the agent), what (the tool in plain words), the outcome and
 * where it ran. Reads the event's documented details; a part the server didn't send is left out.
 * Undefined for any event that isn't an AI agent event.
 */
export function mcpPhrase(event: { action: string; details?: Record<string, unknown> }) {
  if (!event.action.startsWith("mcp.")) return undefined
  const d = event.details ?? {}
  const clientId = text(d.client_id)
  const agent = clientId ? agentWithHost({ client_id: clientId, client_name: text(d.client_name) }) : (text(d.client_name) ?? "an AI agent")
  const tool = text(d.tool) ? toolTitle(text(d.tool)!) : "a call"
  switch (event.action) {
    case "mcp.authorization.connected":
      return `Connected ${agent}`
    case "mcp.authorization.expired":
      return `${agent} signed out: its sign-in expired`
    case "mcp.authorization.disconnected":
      return `Disconnected ${agent}`
    case "mcp.authorization.toolsets_changed": {
      const gained = list(d.gained)
      const lost = list(d.lost)
      const parts = [
        gained.length && `Allowed ${agent}: ${joined(gained)}`,
        lost.length && `No longer allows ${agent}: ${joined(lost)}`,
      ].filter(Boolean)
      return parts.length ? parts.join("; ") : `Changed what ${agent} may do`
    }
    case "mcp.approval.requested":
      return `Approval needed: ${tool}`
    case "mcp.approval.approved":
      return `Approved ${tool}`
    case "mcp.approval.denied":
      return `Denied ${tool}`
    case "mcp.approval.used":
      return `Ran ${tool} with your approval`
    case "mcp.approval.expired":
      return `Approval for ${tool} expired`
    case "mcp.tool.called": {
      const result = text(d.outcome) ? (outcomes[text(d.outcome)!] ?? text(d.outcome)) : undefined
      const where = d.source === "local" ? "on your computer" : d.source === "hosted" ? "hosted" : undefined
      const token = text(d.api_token)
      const notes = [result, where, token && `API token ${token}`].filter(Boolean).join(", ")
      return `${agent} used ${tool}${notes ? ` (${notes})` : ""}`
    }
  }
  return undefined
}

// --- Setup: how each client connects, from the vendors' own docs (read 2026-12-15) ---

export type Setup = {
  id: string
  title: string
  /** The steps in order; a step may carry the command, address or file to copy. */
  steps: { text: string; copy?: { label?: string; code: string } }[]
  /** `pb mcp install <client>`: the local option; absent for clients that only connect to a hosted address. */
  local?: string
  localNote?: string
  /** What the vendor's docs don't settle for this client, shown with a link to them. */
  seeDocs?: string
  /** The vendor's documentation. */
  docs: string
}

/**
 * One setup per client for the hosted address `url`. Syntax read from the vendors' documentation:
 * - Claude Code: https://code.claude.com/docs/en/mcp (`claude mcp add --transport http <name> <url>`, then /mcp to sign in)
 * - Claude Desktop / claude.ai: https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp
 *   (Customize → Connectors → + Add → Add custom connector → URL → Continue → OAuth → Add; Team and Enterprise add it in organization settings)
 * - ChatGPT: https://developers.openai.com/api/docs/guides/developer-mode and
 *   https://help.openai.com/en/articles/12584461-developer-mode-and-full-mcp-apps-in-chatgpt (Plugins → + → Add custom MCP server; Business, Enterprise and Edu)
 * - Cursor: https://cursor.com/docs/mcp (`mcpServers` → name → `url` in ~/.cursor/mcp.json or .cursor/mcp.json; the docs do not name the click that starts sign-in)
 * - VS Code: https://code.visualstudio.com/docs/agent-customization/mcp-servers (the MCP: Add Server command; the file formats differ by
 *   configuration kind, so no file is shown)
 * - Codex: https://developers.openai.com/codex/mcp (`codex mcp add <name> --url <url>`, `codex mcp login <name>`)
 */
export const setups = (url: string): Setup[] => [
  {
    id: "claude-code",
    title: "Claude Code",
    steps: [
      { text: "Add the server.", copy: { code: `claude mcp add --transport http paperboat ${url}` } },
      { text: "In Claude Code, run /mcp, choose paperboat and sign in." },
    ],
    local: "pb mcp install claude-code",
    docs: "https://code.claude.com/docs/en/mcp",
  },
  {
    id: "claude-desktop",
    title: "Claude Desktop",
    steps: [
      { text: "In Claude Desktop or on claude.ai, open Customize → Connectors, choose + Add, then Add custom connector." },
      { text: "Paste the address and choose Continue.", copy: { label: "Address", code: url } },
      { text: "Under Sign-in method choose OAuth, then Add." },
    ],
    local: "pb mcp install claude-desktop",
    seeDocs: "On Team and Enterprise plans an owner adds it in organization settings first.",
    docs: "https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp",
  },
  {
    id: "chatgpt",
    title: "ChatGPT",
    steps: [
      { text: "Open Plugins, choose + and Add custom MCP server." },
      {
        text: "Name it paperboat, paste the server URL and set authentication to OAuth.",
        copy: { label: "Server URL", code: url },
      },
      { text: "Confirm the risk warning, choose Create as a plugin, then Install." },
    ],
    seeDocs: "Custom MCP servers need a Business, Enterprise or Edu plan.",
    docs: "https://help.openai.com/en/articles/12584461-developer-mode-and-full-mcp-apps-in-chatgpt",
  },
  {
    id: "cursor",
    title: "Cursor",
    steps: [
      {
        text: "Add this to ~/.cursor/mcp.json, or .cursor/mcp.json in a project.",
        copy: { label: "mcp.json", code: JSON.stringify({ mcpServers: { paperboat: { url } } }, null, 2) },
      },
    ],
    local: "pb mcp install cursor",
    seeDocs: "Signing in to the server isn't spelled out for this file.",
    docs: "https://cursor.com/docs/mcp",
  },
  {
    id: "vscode",
    title: "VS Code",
    steps: [
      { text: "Run MCP: Add Server from the Command Palette and choose HTTP." },
      { text: "Paste the address and name the server paperboat.", copy: { label: "Address", code: url } },
      { text: "Sign in when VS Code asks." },
    ],
    local: "pb mcp install vscode",
    seeDocs: "Where VS Code keeps the server depends on how you set it up.",
    docs: "https://code.visualstudio.com/docs/agent-customization/mcp-servers",
  },
  {
    id: "codex",
    title: "Codex",
    steps: [
      { text: "Add the server.", copy: { code: `codex mcp add paperboat --url ${url}` } },
      { text: "Sign in.", copy: { code: "codex mcp login paperboat" } },
    ],
    local: "pb mcp install codex",
    docs: "https://developers.openai.com/codex/mcp",
  },
  {
    id: "other",
    title: "Another agent",
    steps: [
      { text: "Add an MCP server of the type HTTP (also called remote or streamable HTTP) with this address.", copy: { label: "Address", code: url } },
      { text: "Sign in when the agent asks." },
      {
        text: "No browser, as in CI? Send an API token from Access → API tokens with every request instead. Calls that need your approval are then refused here. But an agent that holds the token can also call the Paperboat API directly, where nothing asks you, so give the token only the machines and permissions the agent needs.",
        copy: { label: "Header", code: "Authorization: Bearer <API token>" },
      },
    ],
    local: "pb mcp install gemini-cli",
    localNote: "Also for windsurf, zed, opencode and copilot-cli. For any other agent, add the command pb with the argument mcp.",
    docs: "https://modelcontextprotocol.io/clients",
  },
]
