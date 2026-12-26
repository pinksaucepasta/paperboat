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
    queryFn: ({ signal }) => api<Data<"/v1/mcp-approvals/{id}">>(`mcp-approvals/${encodeURIComponent(id)}`, { signal }),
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
  {
    id: "machines",
    title: "Machines",
    allows: "Keep machines awake or let them sleep. Renaming, offering an exit node and removing ask you each time.",
  },
  {
    id: "tunnels",
    title: "Tunnels",
    allows:
      "Create private tunnels and pause or stop tunnels. Opening one to other people, resuming, extending and deleting ask you each time.",
  },
  {
    id: "access",
    title: "Who can open links",
    allows: "Make a tunnel private and take people off its list. Letting more people in asks you each time.",
  },
  {
    id: "network",
    title: "Services and local devices",
    allows: "Find and wake devices on a machine’s network, and unpublish services. Publishing one asks you each time.",
  },
  { id: "sessions", title: "Terminal sessions", allows: "Close terminal sessions. It asks you each time." },
  { id: "team", title: "Teams", allows: "Invite people to your teams. It asks you each time." },
  {
    id: "account",
    title: "Activity and recipes",
    allows: "Read your activity, with who signed in from where, and your recipes. It changes nothing.",
  },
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
export const newlyGranted = (held: readonly string[], next: readonly string[]) =>
  next.filter((id) => !held.includes(id))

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

/** True only for an http:// redirect to this computer (localhost, 127.x.x.x or ::1) with no userinfo. */
export function isLoopbackRedirect(address: string): boolean {
  try {
    const url = new URL(address)
    if (url.protocol !== "http:" || url.username || url.password) return false
    const host = url.hostname.toLowerCase()
    if (host === "localhost" || host === "[::1]" || host === "::1") return true
    const parts = host.split(".")
    return (
      parts.length === 4 &&
      parts.every((part) => /^\d+$/.test(part) && Number(part) >= 0 && Number(part) <= 255) &&
      parts[0] === "127"
    )
  } catch {
    return false
  }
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
  access_get: "Show who can open a link",
  access_set: "Change who can open a link",
  access_key_delete: "Delete an access key",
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
  denied: "Denied. The agent can’t run this action.",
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
  if (!/^agent(_approval)?\./.test(event.action)) return undefined
  const d = event.details ?? {}
  const clientId = text(d.client_id)
  const agent = clientId
    ? agentWithHost({ client_id: clientId, client_name: text(d.client_name) })
    : (text(d.client_name) ?? "an AI agent")
  const tool = text(d.tool) ? toolTitle(text(d.tool)!) : "a call"
  switch (event.action) {
    case "agent.connected":
      return `Connected ${agent}`
    case "agent.sign_in_expired":
      return `${agent} signed out: its sign-in expired`
    case "agent.disconnected":
      return `Disconnected ${agent}`
    case "agent.permissions_changed": {
      const gained = list(d.gained)
      const lost = list(d.lost)
      const parts = [
        gained.length && `Allowed ${agent}: ${joined(gained)}`,
        lost.length && `No longer allows ${agent}: ${joined(lost)}`,
      ].filter(Boolean)
      return parts.length ? parts.join("; ") : `Changed what ${agent} may do`
    }
    case "agent_approval.requested":
      return `Approval needed: ${tool}`
    case "agent_approval.approved":
      return `Approved ${tool}`
    case "agent_approval.denied":
      return `Denied ${tool}`
    case "agent_approval.used":
      return `Ran ${tool} with your approval`
    case "agent_approval.expired":
      return `Approval for ${tool} expired`
    case "agent.tool_called": {
      const result = text(d.outcome) ? (outcomes[text(d.outcome)!] ?? text(d.outcome)) : undefined
      const where = d.source === "local" ? "on your computer" : d.source === "hosted" ? "hosted" : undefined
      const token = text(d.api_token)
      const notes = [result, where, token && `API token ${token}`].filter(Boolean).join(", ")
      return `${agent} used ${tool}${notes ? ` (${notes})` : ""}`
    }
  }
  return undefined
}

// --- Setup: how each client connects, from the vendors' own docs (`docs` of each, read 2026-12-23) ---

export type Setup = {
  id: string
  title: string
  /** The steps in order; a step may carry the command, address or file to copy. `label` names it for screen readers. */
  steps: { text: string; copy?: { label: string; code: string } }[]
  /** `pb mcp install <client>`: the local option; absent for clients set up only in their own settings. */
  local?: string
  localNote?: string
  /** What the person must know first, such as a command to finish signing in. */
  note?: string
  /** The vendor's documentation, when it has a useful page for this. */
  docs?: string
}

const signsIn = "It asks you to sign in."
const token = "Use an API token with only what it needs."

/**
 * One setup per client for the hosted address `url`. Every client `pb mcp install` knows is here under the same id
 * (mcpAgents in cli/cmd/pb/mcp_install.go), then the ones with settings pb can't write.
 */
export function setups(url: string, { windows }: { windows?: boolean } = {}): Setup[] {
  const json = (value: unknown) => JSON.stringify(value, null, 2)
  const fileAt = (unix: string, win: string) =>
    windows === true ? win : windows === false ? unix : `${unix} (${win} on Windows)`
  /** A client that reads its servers from a file: `entry` under `keys` in `file`. */
  const inFile = (
    id: string,
    title: string,
    file: string,
    docs: string,
    entry: Record<string, unknown> = { url },
    { keys = ["mcpServers"], note = signsIn }: { keys?: string[]; note?: string } = {},
  ): Setup => ({
    id,
    title,
    steps: [
      {
        text: `Add this to ${file}.`,
        copy: {
          label: "Settings",
          code: json(keys.reduceRight<unknown>((inner, key) => ({ [key]: inner }), { paperboat: entry })),
        },
      },
    ],
    local: `pb mcp install ${id}`,
    note,
    docs,
  })
  const address = { label: "Address", code: url }
  const bearer = { url, headers: { Authorization: "Bearer <API token>" } }
  return [
    {
      id: "claude-code",
      title: "Claude Code",
      steps: [
        {
          text: "Add it, then run /mcp in Claude Code to sign in.",
          copy: { label: "Command", code: `claude mcp add --transport http paperboat ${url}` },
        },
      ],
      local: "pb mcp install claude-code",
      docs: "https://code.claude.com/docs/en/mcp",
    },
    {
      id: "claude-desktop",
      title: "Claude Desktop",
      steps: [
        { text: "Open Customize (or Plugins), then Connectors. Choose Add, then Add custom connector." },
        { text: "Paste the address, choose OAuth and sign in.", copy: address },
      ],
      local: "pb mcp install claude-desktop",
      note: "On Team and Enterprise, an owner adds it first.",
      docs: "https://claude.com/docs/connectors/getting-started",
    },
    {
      id: "chatgpt",
      title: "ChatGPT",
      steps: [
        { text: "Open Plugins, press + and choose Add custom MCP server." },
        { text: "Paste the address and choose OAuth.", copy: address },
        { text: 'Tick "I understand and want to continue", then click Create as a plugin.' },
        { text: "Install the plugin." },
      ],
      docs: "https://help.openai.com/en/articles/12584461-developer-mode-and-full-mcp-apps-in-chatgpt",
    },
    {
      id: "codex",
      title: "Codex",
      steps: [
        {
          text: "Add it. It asks you to sign in.",
          copy: { label: "Command", code: `codex mcp add paperboat --url ${url}` },
        },
        {
          text: "If sign-in didn’t finish, run this.",
          copy: { label: "Command", code: "codex mcp login paperboat" },
        },
      ],
      local: "pb mcp install codex",
      docs: "https://learn.chatgpt.com/docs/extend/mcp.md",
    },
    inFile("cursor", "Grok Build", "~/.cursor/mcp.json", "https://docs.grok.com/build/agents-window/mcp", undefined, {
      note: "Formerly Cursor; it still reads this file. It asks you to sign in.",
    }),
    {
      id: "vscode",
      title: "VS Code",
      steps: [{ text: "Run MCP: Add Server, choose HTTP and paste the address.", copy: address }],
      local: "pb mcp install vscode",
      docs: "https://code.visualstudio.com/docs/agents/reference/mcp-configuration",
    },
    inFile(
      "copilot-cli",
      "Copilot CLI",
      "~/.copilot/mcp-config.json",
      "https://docs.github.com/en/copilot/how-tos/copilot-cli/customize-copilot/add-mcp-servers",
      { type: "http", url, tools: ["*"] },
    ),
    {
      id: "antigravity",
      title: "Antigravity",
      steps: [
        {
          text: "Add this to ~/.gemini/config/mcp_config.json.",
          copy: { label: "Settings", code: json({ mcpServers: { paperboat: { serverUrl: url } } }) },
        },
        { text: "Open Plugins, Installed, MCP Servers and click Authenticate." },
        { text: "Sign in in the browser, then paste the code it gives you." },
      ],
      local: "pb mcp install antigravity",
      docs: "https://antigravity.google/docs/mcp",
    },
    inFile("gemini-cli", "Gemini CLI", "~/.gemini/settings.json", "https://geminicli.com/docs/tools/mcp-server.md", {
      httpUrl: url,
    }),
    inFile(
      "devin-desktop",
      "Devin Desktop",
      fileAt("~/.config/devin/mcp_config.json", "%APPDATA%\\devin\\mcp_config.json"),
      "https://docs.devin.ai/cli/extensibility/mcp/configuration.md",
      { url, transport: "http" },
    ),
    inFile(
      "zed",
      "Zed",
      fileAt("~/.config/zed/settings.json", "%APPDATA%\\Zed\\settings.json"),
      "https://zed.dev/docs/ai/mcp",
      { url },
      { keys: ["context_servers"] },
    ),
    {
      id: "opencode",
      title: "OpenCode",
      steps: [
        {
          text: "Add it.",
          copy: { label: "Command", code: `opencode mcp add paperboat --global --url ${url}` },
        },
        { text: "Run /mcps in OpenCode, select paperboat and sign in." },
      ],
      local: "pb mcp install opencode",
      docs: "https://opencode.ai/docs/mcp-servers/",
    },
    inFile(
      "kilo",
      "Kilo Code",
      "~/.config/kilo/kilo.json",
      "https://kilo.ai/docs/automate/mcp/using-in-kilo-code",
      { type: "remote", url, enabled: true },
      { keys: ["mcp"] },
    ),
    {
      ...inFile(
        "cline",
        "Cline",
        "~/.cline/data/settings/cline_mcp_settings.json, or Cline’s MCP settings",
        "https://docs.cline.bot/mcp/mcp-overview.md",
        { type: "streamableHttp", url },
      ),
      localNote: "For Cline CLI. In an editor, add pb mcp in Cline’s MCP Servers panel.",
    },
    inFile("kiro", "Kiro", "~/.kiro/settings/mcp.json", "https://kiro.dev/docs/mcp/configuration/"),
    inFile(
      "junie",
      "Junie",
      "~/.junie/mcp/mcp.json",
      "https://junie.jetbrains.com/docs/junie-cli-mcp-configuration.html",
      undefined,
      { note: "Then run /mcp authorize paperboat." },
    ),
    {
      id: "goose",
      title: "Goose",
      steps: [
        {
          text: `Add this under extensions in ${
            windows === true ? "%APPDATA%\\Block\\goose\\config\\config.yaml" : "~/.config/goose/config.yaml"
          }.`,
          copy: {
            label: "Settings",
            code: `  paperboat:\n    name: Paperboat\n    enabled: true\n    type: streamable_http\n    uri: ${url}\n    timeout: 300`,
          },
        },
      ],
      local: "pb mcp install goose",
      note: windows === undefined ? `On Windows: %APPDATA%\\Block\\goose\\config\\config.yaml. ${signsIn}` : signsIn,
      docs: "https://goose-docs.ai/docs/getting-started/using-extensions",
    },
    inFile(
      "amp",
      "Amp",
      "~/.config/amp/settings.json",
      "https://ampcode.com/docs/markdown/customize/mcp",
      { url },
      { keys: ["amp.mcpServers"] },
    ),
    inFile("warp", "Warp", "~/.warp/.mcp.json", "https://docs.warp.dev/agents/capabilities/mcp.md"),
    inFile(
      "droid",
      "Factory Droid",
      "~/.factory/mcp.json",
      "https://docs.factory.com/harness/mcp.md",
      { type: "http", url },
      { note: "Then run droid mcp auth (or /mcp)." },
    ),
    {
      id: "grok",
      title: "Grok Build CLI",
      steps: [
        {
          text: "Add it and sign in.",
          copy: { label: "Command", code: `grok mcp add --transport http paperboat ${url}` },
        },
      ],
      local: "pb mcp install grok",
      docs: "https://docs.grok.com/build/features/mcp-servers",
    },
    inFile(
      "qwen-code",
      "Qwen Code",
      "~/.qwen/settings.json",
      "https://github.com/QwenLM/qwen-code/blob/main/docs/users/features/mcp.md",
      { httpUrl: url },
    ),
    inFile(
      "kimi-code",
      "Kimi Code",
      "~/.kimi-code/mcp.json",
      "https://moonshotai.github.io/kimi-code/en/customization/mcp",
      { url },
      {
        note: "Then run /mcp-config login paperboat.",
      },
    ),
    inFile(
      "auggie",
      "Auggie",
      "~/.augment/settings.json",
      "https://docs.augmentcode.com/cli/integrations.md",
      { type: "http", ...bearer },
      { note: token },
    ),
    inFile(
      "lm-studio",
      "LM Studio",
      "~/.lmstudio/mcp.json",
      "https://lmstudio.ai/docs/integrations/mcp-remote.md",
      undefined,
      { note: "It opens the browser to sign in." },
    ),
    inFile(
      "visual-studio",
      "Visual Studio",
      "%USERPROFILE%\\.mcp.json",
      "https://learn.microsoft.com/en-us/visualstudio/ide/mcp-servers",
      { type: "http", url },
      { keys: ["servers"], note: "Then choose Authentication Required above the entry." },
    ),
    {
      id: "jetbrains",
      title: "JetBrains AI Assistant",
      steps: [
        {
          text: "Add this in Settings, under Tools, AI Assistant, Model Context Protocol.",
          copy: { label: "Settings", code: json({ mcpServers: { paperboat: { command: "pb", args: ["mcp"] } } }) },
        },
      ],
      note: "If it can’t find pb, give the full path.",
      docs: "https://www.jetbrains.com/help/ai-assistant/mcp.html",
    },
    {
      id: "trae",
      title: "Trae",
      steps: [
        {
          text: "Add this in Settings, under MCP.",
          copy: { label: "Settings", code: json({ mcpServers: { paperboat: { command: "pb", args: ["mcp"] } } }) },
        },
      ],
      note: "If it can’t find pb, give the full path.",
      docs: "https://docs.trae.ai/ide/add-mcp-servers",
    },
    {
      id: "other",
      title: "Another agent",
      steps: [{ text: "Add this address as an HTTP MCP server and sign in.", copy: address }],
      note: "No browser? Send an API token as Bearer, with only what the agent needs.",
      local: "pb mcp",
      localNote: "Add this as its command.",
    },
  ]
}
