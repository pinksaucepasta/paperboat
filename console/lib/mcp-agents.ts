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

/** The toolsets an agent can be allowed to change, in the order they are listed, with what each allows. */
export const writeToolsets = [
  { id: "machines", title: "Machines", allows: "rename, restart and remove your machines" },
  { id: "tunnels", title: "Tunnels", allows: "open and close tunnels" },
  { id: "previews", title: "Previews", allows: "open and close previews" },
  { id: "sessions", title: "Terminal sessions", allows: "start, type into and close terminal sessions" },
  { id: "teams", title: "Teams", allows: "change teams and their members" },
  { id: "domains", title: "Domains", allows: "add and remove domains" },
] as const

const toolsetTitle = (id: string) => writeToolsets.find((set) => set.id === id)?.title ?? id

/** The toolsets to list for one agent: the known ones, then any other the server says it holds. */
export const toolsetsFor = (client: Pick<McpClient, "write_toolsets">) => [
  ...writeToolsets.map((set) => ({ id: set.id as string, title: set.title, allows: set.allows as string })),
  ...client.write_toolsets
    .filter((id) => !writeToolsets.some((set) => set.id === id))
    .map((id) => ({ id, title: id, allows: `use its ${id} tools that change things` })),
]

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

/** The call's arguments exactly as sent, indented; nothing dropped or shortened. */
export const argumentsText = (args: McpApproval["arguments"]) => JSON.stringify(args, null, 2)

const sentences = {
  pending: "",
  approved: "Approved. The agent can run this call once.",
  denied: "Denied. The agent was refused.",
  expired: "Expired. Ask the agent to try again.",
  used: "Approved and already run once.",
} satisfies Record<McpApproval["state"], string>

/** What a finished approval says; empty while it still waits for a decision. */
export const approvalStateText = (state: McpApproval["state"]) => sentences[state]

// --- Activity: events the server files under "mcp." (connects, grants, approvals, tool calls) ---

const outcomes: Record<string, string> = {
  ok: "Succeeded",
  error: "Failed",
  denied: "Denied",
  timeout: "Timed out",
  approved: "Approved",
  expired: "Expired",
  used: "Run once",
}

const text = (value: unknown) => (typeof value === "string" && value ? value : undefined)

/**
 * An MCP event's parts for the Logs page: which agent, which tool, the outcome, and whether the call ran locally
 * (pb mcp) or on the hosted endpoint. Reads the event's documented details; a part the server didn't send is absent.
 */
export function mcpEvent(event: { action: string; details?: Record<string, unknown> }) {
  if (!event.action.startsWith("mcp.")) return undefined
  const d = event.details ?? {}
  const clientId = text(d.client_id)
  const agent = text(d.client_name) ?? (clientId ? agentHost(clientId) : undefined)
  const tool = text(d.tool)
  const result = text(d.outcome) ?? text(d.state)
  const outcome = result ? (outcomes[result] ?? result) : undefined
  const route = [text(d.source), text(d.transport), event.action].join(" ").toLowerCase()
  const where = /\blocal\b|\.local\b/.test(route) ? "Local" : /\bhosted\b|\.hosted\b/.test(route) ? "Hosted" : undefined
  const toolsets = Array.isArray(d.write_toolsets)
    ? d.write_toolsets.filter((entry): entry is string => typeof entry === "string").map(toolsetTitle)
    : undefined
  return { agent, tool, outcome, where, toolsets }
}

/** The detail keys `mcpEvent` shows as named lines, so the drawer doesn't repeat them raw. */
export const mcpDetailKeys = ["client_id", "client_name", "tool", "outcome", "state", "source", "transport", "write_toolsets"]

// --- Setup: how each client connects, from the vendors' own docs (checked 2026-12-15) ---

export type Setup = {
  id: string
  title: string
  /** Steps in words, for clients configured through a screen. */
  steps?: string[]
  /** Commands or files to copy. */
  blocks?: { label?: string; code: string }[]
  /** `pb mcp install <client>`: the local option; absent for clients that only connect to a hosted address. */
  local?: string
  /** The vendor's documentation, cited from the code, not shown. */
  docs: string
}

/**
 * One setup per client for the hosted address `url`. Syntax checked against:
 * - Claude Code: https://code.claude.com/docs/en/mcp (`claude mcp add --transport http <name> <url>`, then /mcp to sign in)
 * - Claude Desktop / claude.ai: https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp
 * - ChatGPT: https://developers.openai.com/api/docs/guides/developer-mode (plugins: "Add custom MCP server")
 * - Cursor: https://cursor.com/docs/mcp (`mcpServers` with `url` in ~/.cursor/mcp.json)
 * - VS Code: https://code.visualstudio.com/docs/agents/reference/mcp-configuration (`servers` with `type: "http"` in mcp.json)
 * - Codex: https://learn.chatgpt.com/docs/extend/mcp?surface=cli ([mcp_servers.<name>] url in ~/.codex/config.toml, `codex mcp login`)
 */
export const setups = (url: string): Setup[] => [
  {
    id: "claude-code",
    title: "Claude Code",
    blocks: [{ code: `claude mcp add --transport http paperboat ${url}` }],
    steps: ["In Claude Code, run /mcp, choose paperboat and sign in."],
    local: "pb mcp install claude-code",
    docs: "https://code.claude.com/docs/en/mcp",
  },
  {
    id: "claude-desktop",
    title: "Claude Desktop and claude.ai",
    steps: [
      "Open Customize → Connectors and choose Add custom connector.",
      "Paste the address below and choose Continue, then Add.",
      "Connect it and sign in to Paperboat.",
    ],
    blocks: [{ label: "Address", code: url }],
    local: "pb mcp install claude-desktop",
    docs: "https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp",
  },
  {
    id: "chatgpt",
    title: "ChatGPT",
    steps: [
      "On the web, open Plugins, choose + and Add custom MCP server.",
      "Name it Paperboat, paste the address below as the server URL and choose OAuth.",
      "Confirm the warning, choose Create as a plugin, then install it.",
    ],
    blocks: [{ label: "Server URL", code: url }],
    docs: "https://developers.openai.com/api/docs/guides/developer-mode",
  },
  {
    id: "cursor",
    title: "Cursor",
    steps: ["Add this to ~/.cursor/mcp.json (or .cursor/mcp.json in a project), then restart Cursor and sign in."],
    blocks: [{ label: "mcp.json", code: JSON.stringify({ mcpServers: { paperboat: { url } } }, null, 2) }],
    local: "pb mcp install cursor",
    docs: "https://cursor.com/docs/mcp",
  },
  {
    id: "vscode",
    title: "VS Code",
    steps: ["Add this to .vscode/mcp.json (or your profile's mcp.json for every workspace), then start the server and sign in."],
    blocks: [{ label: "mcp.json", code: JSON.stringify({ servers: { paperboat: { type: "http", url } } }, null, 2) }],
    local: "pb mcp install vscode",
    docs: "https://code.visualstudio.com/docs/agents/reference/mcp-configuration",
  },
  {
    id: "codex",
    title: "Codex",
    steps: ["Add this to ~/.codex/config.toml, then sign in."],
    blocks: [
      { label: "config.toml", code: `[mcp_servers.paperboat]\nurl = ${JSON.stringify(url)}` },
      { label: "Sign in", code: "codex mcp login paperboat" },
    ],
    local: "pb mcp install codex",
    docs: "https://learn.chatgpt.com/docs/extend/mcp?surface=cli",
  },
]
