"use client"

import { keepPreviousData, queryOptions } from "@tanstack/react-query"
import { api, offsetPage, idempotencyKey, type Data, type Schemas } from "@/lib/api"
import { keepWithinWorkspace, queryKeys } from "@/lib/query-keys"

// Connected AI agents (hosted MCP clients) and what each may change: types from the OpenAPI document.

export type McpClient = Schemas["McpClient"]

/** A page of the signed-in person's connected agents, newest first. */
export const mcpClientsQuery = (page: number) =>
  queryOptions({
    queryKey: [...queryKeys.mcpClients, page],
    queryFn: ({ signal }) => offsetPage<McpClient>("mcp-clients", page, signal),
    placeholderData: keepPreviousData,
  })

/** A connected agent of a team's member: everybody's for its owner and admins, one's own for others. */
export type TeamAgent = Schemas["TeamAgent"]

export const teamAgentsQuery = (team: string, page: number) =>
  queryOptions({
    queryKey: [...queryKeys.teamAgents(team), page],
    queryFn: ({ signal }) => offsetPage<TeamAgent>(`teams/${encodeURIComponent(team)}/agents`, page, signal),
    placeholderData: keepWithinWorkspace(team),
  })

const teamAgent = (team: string, id: string) => `teams/${encodeURIComponent(team)}/agents/${encodeURIComponent(id)}`

/** The person's own word, after signing in at the company, for an agent from before the team required that. */
export const approveTeamAgent = (team: string, id: string) =>
  api<unknown>(`${teamAgent(team, id)}/approve`, { method: "POST", headers: once() })

export const removeTeamAgent = (team: string, id: string) =>
  api<unknown>(teamAgent(team, id), { method: "DELETE", headers: once() })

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

/** The person's own word for an agent their company's sign-in could have connected. */
export const approveMcpClient = (id: string) =>
  api<unknown>(`mcp-clients/${encodeURIComponent(id)}/approve`, { method: "POST", headers: once() })

export function disconnectMcpClient(id: string) {
  return api<Data<"/v1/mcp-clients/{id}", "delete">>(`mcp-clients/${encodeURIComponent(id)}`, {
    method: "DELETE",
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
    allows: "Change and remove machines, close terminals.",
  },
  { id: "tunnels", title: "Tunnels", allows: "Create, change, share and delete tunnels." },
  { id: "network", title: "Services", allows: "Publish services, find and wake devices." },
  { id: "team", title: "Teams", allows: "Invite people to your teams." },
  { id: "account", title: "Activity", allows: "Read your activity log and recipes." },
] as const

const titles = (ids: readonly string[]) =>
  writeToolsets
    .filter((set) => ids.includes(set.id))
    .map((set) => set.title)
    .join(", ")

/** What an agent may change, in a few words. */
export const accessText = (client: Pick<McpClient, "write_toolsets">) => titles(client.write_toolsets) || "Only reads"

/** What an app is called: its own spelling when we know it, otherwise the name it gave. */
export const appName = (name: string) => appTitles.get(nameKey(name)) ?? name

type Named = { client_id?: string; client_name?: string | null }

/** The name the agent gave, else the site its client id is on. Never an id. */
function givenName({ client_id = "", client_name }: Named) {
  if (client_name?.trim()) return appName(client_name.trim())
  return webHost(client_id)
}

export const agentName = (client: Named) => givenName(client) ?? "AI agent"

/** The site of a web address; undefined for anything else (an id, this computer, an app's own scheme). */
export function webHost(address: string) {
  const url = URL.canParse(address) ? new URL(address) : undefined
  return url?.protocol === "https:" ? url.host : undefined
}

// --- Activity: events the server files under the "agents" area (connects, permissions, tool calls) ---

/** Each tool as [what it does, what it did]. */
const toolWords: Record<string, [string, string]> = {
  overview: ["look at the overview", "looked at the overview"],
  machine_list: ["list machines", "listed machines"],
  machine_get: ["look at a machine", "looked at a machine"],
  machine_update: ["change a machine", "changed a machine"],
  machine_revoke: ["remove a machine", "removed a machine"],
  session_list: ["list terminals", "listed terminals"],
  session_close: ["close a terminal", "closed a terminal"],
  session_read: ["read a terminal", "read a terminal"],
  session_type: ["type into a terminal", "typed into a terminal"],
  session_open: ["open a terminal", "opened a terminal"],
  tunnel_list: ["list tunnels", "listed tunnels"],
  tunnel_get: ["look at a tunnel", "looked at a tunnel"],
  tunnel_create: ["create a tunnel", "created a tunnel"],
  tunnel_update: ["change a tunnel", "changed a tunnel"],
  tunnel_delete: ["delete a tunnel", "deleted a tunnel"],
  access_get: ["see who can open a tunnel", "looked at who can open a tunnel"],
  access_set: ["change who can open a tunnel", "changed who can open a tunnel"],
  access_key_delete: ["delete an access key", "deleted an access key"],
  service_list: ["list services", "listed services"],
  service_publish: ["publish a service", "published a service"],
  service_unpublish: ["unpublish a service", "unpublished a service"],
  service_wake: ["wake a device", "woke a device"],
  lan_discover: ["find local devices", "looked for local devices"],
  team_get: ["look at a team", "looked at a team"],
  team_invite: ["invite someone to a team", "invited someone to a team"],
  policy_get: ["read the access policy", "read the access policy"],
  policy_explain: ["check who has access", "checked who has access"],
  activity: ["read the activity log", "read the activity log"],
  recipe_list: ["list recipes", "listed recipes"],
  exec: ["run a command", "ran a command"],
  exec_continue: ["continue a command", "continued a command"],
  file_read: ["read a file", "read a file"],
  file_write: ["write a file", "wrote a file"],
  file_edit: ["edit a file", "edited a file"],
  file_send: ["send files", "sent files"],
  exit_node_use: ["change the exit node", "changed the exit node"],
  diagnose: ["check what is wrong", "checked what is wrong"],
  env_names: ["list ENV names", "listed ENV names"],
}

const text = (value: unknown) => (typeof value === "string" && value ? value : undefined)
const list = (value: unknown) =>
  Array.isArray(value) ? value.filter((entry): entry is string => typeof entry === "string") : []

/**
 * An agent event in words for the Logs list: which agent and what happened. Undefined for any event that isn't an AI
 * agent event.
 */
export function mcpPhrase(event: { action: string; details?: Record<string, unknown> }) {
  if (!event.action.startsWith("agent.")) return undefined
  const d = event.details ?? {}
  const agent = givenName({ client_id: text(d.client_id), client_name: text(d.client_name) }) ?? "an AI agent"
  switch (event.action) {
    case "agent.confirmed":
      return `Approved ${agent}`
    case "agent.approved":
      return `Approved ${agent} for the team`
    case "agent.removed":
      return `Removed ${agent} from the team`
    case "agent.connected": {
      const allowed = titles(list(d.toolsets))
      return `Connected ${agent}${allowed && `: ${allowed}`}`
    }
    case "agent.refused":
      return `Refused to connect ${agent}`
    case "agent.signed_out":
      return `${agent} signed itself out`
    case "agent.token_reused":
      return `${agent} was signed out: a used token came back`
    case "agent.sign_in_expired":
      return `${agent} was signed out: its sign-in expired`
    case "agent.disconnected":
      return `Disconnected ${agent}`
    case "agent.permissions_changed": {
      const gained = titles(list(d.gained))
      const lost = titles(list(d.lost))
      if (gained) return `Allowed ${agent}: ${gained}${lost && `; stopped allowing: ${lost}`}`
      return lost ? `Stopped allowing ${agent}: ${lost}` : `Changed what ${agent} may do`
    }
    case "agent.tool_called": {
      const tool = text(d.tool) ?? "a tool"
      const [can, did] = toolWords[tool] ?? [`use ${tool.replaceAll("_", " ")}`, `used ${tool.replaceAll("_", " ")}`]
      if (d.outcome === "denied") return `${agent} tried to ${can}` // the row says Denied and why
      if (d.outcome === "error") return `${agent} could not ${can}`
      if (d.outcome === "timeout") return `${agent} could not ${can} in time`
      return `${agent} ${did}`
    }
  }
  return undefined
}

/** The details of an agent event its phrase already says, and ids: the log's drawer leaves them to the copied JSON. */
export const mcpSaid = [
  ...["client_id", "client_name", "authorization_id", "machine_id", "terminal_session_id"],
  ...["tool", "outcome", "toolsets", "gained", "lost"],
]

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

/** Listed first, before "Show all". */
export const popularSetups = [
  ...["claude-desktop", "claude-code", "chatgpt", "codex", "cursor", "vscode", "gemini-cli", "opencode"],
]

/** Whether the agent signs in at `url`, and so shows up under Connected agents: not with pb, and not with an API token. */
export const signsInAt = (setup: Setup, url: string) =>
  setup.steps.some((step) => step.copy?.code.includes(url) && !step.copy.code.includes("Authorization"))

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
    { keys = ["mcpServers"], note }: { keys?: string[]; note?: string } = {},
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
      title: "Claude",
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
    inFile("cursor", "Grok Build", "~/.cursor/mcp.json", "https://docs.grok.com/build/agents-window/mcp"),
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
    inFile("auggie", "Auggie", "~/.augment/settings.json", "https://docs.augmentcode.com/cli/integrations.md", {
      type: "http",
      ...bearer,
    }),
    inFile("lm-studio", "LM Studio", "~/.lmstudio/mcp.json", "https://lmstudio.ai/docs/integrations/mcp-remote.md"),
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

// --- Names: after the setups, whose titles they take ---

/** "Claude Code (paperboat)", "claude-code" and "claude_code" are one app. */
const nameKey = (name: string) =>
  name
    .toLowerCase()
    .replace(/\s*\([^)]*\)$/, "")
    .replaceAll(/[^a-z0-9]+/g, "-")
    .replace(/(-mcp)?-client$/, "")

/** The apps in `setups` by their id and title, and by the other names they give themselves. */
const appTitles = new Map([
  ...setups("")
    .filter((setup) => setup.id !== "other")
    .flatMap((setup) => [[setup.id, setup.title] as const, [nameKey(setup.title), setup.title] as const]),
  ["claude-ai", "Claude"],
  ["cursor-vscode", "Grok Build"],
  ["visual-studio-code", "VS Code"],
])
