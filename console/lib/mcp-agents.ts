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
  { id: "machines", title: "Machines", allows: "Rename machines, change when they sleep and revoke them." },
  {
    id: "tunnels",
    title: "Tunnels",
    allows: "Rename, extend, pause, resume, stop and delete tunnels, and remove their routes and domains.",
  },
  { id: "previews", title: "Previews", allows: "Stop and delete previews." },
  { id: "sessions", title: "Terminal sessions", allows: "Rename, close and delete terminal sessions." },
  { id: "teams", title: "Teams", allows: "Invite people to your teams." },
  { id: "domains", title: "Domains", allows: "Remove a domain." },
] as const

export const toolsetTitle = (id: string) => writeToolsets.find((set) => set.id === id)?.title ?? id

/** The toolsets to list for one agent: the known ones, then any other the server says it holds. */
export const toolsetsFor = (client: Pick<McpClient, "write_toolsets">) => [
  ...writeToolsets.map((set) => ({ id: set.id as string, title: set.title, allows: set.allows as string })),
  ...client.write_toolsets
    .filter((id) => !writeToolsets.some((set) => set.id === id))
    .map((id) => ({ id, title: id, allows: `Use its ${id} tools that change things.` })),
]

/** What an agent may do, in one line: "Read only" or "Can change: Machines, Tunnels". */
export const accessText = (client: Pick<McpClient, "write_toolsets">) =>
  client.write_toolsets.length ? `Can change: ${client.write_toolsets.map(toolsetTitle).join(", ")}` : "Read only"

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

/** The call's arguments exactly as sent, indented; nothing dropped or shortened. */
export const argumentsText = (args: McpApproval["arguments"]) => JSON.stringify(args, null, 2)

/** The call's arguments as label–value rows: text as it is, anything else as indented JSON. Nothing is cut. */
export const argumentRows = (args: McpApproval["arguments"]) =>
  Object.entries(args).map(([key, value]) => ({
    key,
    value: typeof value === "string" ? value : JSON.stringify(value, null, 2),
  }))

const toolTitles: Record<string, string> = {
  machine_rename: "Rename a machine",
  machine_availability: "Change when a machine sleeps",
  machine_revoke: "Revoke a machine",
  tunnel_rename: "Rename a tunnel",
  tunnel_extend: "Extend a tunnel",
  tunnel_pause: "Pause a tunnel",
  tunnel_resume: "Resume a tunnel",
  tunnel_stop: "Stop a temporary tunnel",
  tunnel_delete: "Delete a tunnel",
  tunnel_route_remove: "Remove a tunnel route",
  tunnel_domain_remove: "Remove a tunnel domain",
  preview_stop: "Stop a preview",
  preview_delete: "Delete a preview",
  session_rename: "Rename a terminal session",
  session_close: "Close a terminal session",
  session_delete: "Delete a terminal session",
  team_invite: "Invite someone to a team",
  domain_remove: "Remove a domain",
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
  const agent = text(d.client_name) ?? (clientId ? agentHost(clientId) : "an AI agent")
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
        gained.length && `Allowed ${agent} to change ${joined(gained)}`,
        lost.length && `Stopped ${agent} changing ${joined(lost)}`,
      ].filter(Boolean)
      return parts.length ? parts.join("; ") : `Changed what ${agent} can change`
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
      const notes = [result, where].filter(Boolean).join(", ")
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
    title: "Claude Desktop and claude.ai",
    steps: [
      { text: "Open Customize → Connectors, choose + Add, then Add custom connector." },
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
      { text: "Restart Cursor." },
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
]
