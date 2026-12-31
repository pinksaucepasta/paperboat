import type { PublicationFilters } from "@/lib/tunnels"

/**
 * Query keys shared by browser queries (`lib/api.ts`) and the server prefetch
 * (`lib/server/prefetch.ts`), so data fetched on the server lands where the browser looks for it.
 */
export const queryKeys = {
  me: ["me"],
  preferences: ["me", "preferences"],
  clientConfig: ["client-configuration"],
  announcements: ["announcements"],
  workspaces: ["workspaces"],
  machines: (workspace: string) => ["machines", workspace],
  /** One page of the Machines table: search text, filters, page number; `source` is a Machines page tab. */
  machineList: (workspace: string, text: string, filters: object, page: number, source?: string) =>
    ["machines", workspace, "list", text, filters, page, ...(source ? [source] : [])] as const,
  /** One page of the Machines page's Apps tab: search text, page number. Under "machines", so a workspace change refetches it too. */
  usage: (workspace: string, period: string) => ["usage", period, workspace],
  billing: (workspace: string) => ["billing", workspace],
  billingProducts: (workspace: string) => ["billing-products", workspace],
  inboxRequests: (workspace: string) => ["team-inbox", workspace],
  /** A workspace's API tokens of one `state`, searched by `q`; without `state` it is the prefix of every list (to invalidate). */
  apiTokens: (workspace: string, state?: "active" | "ended", q = "") =>
    state ? (["api-tokens", workspace, state, q] as const) : (["api-tokens", workspace] as const),
  mcpClients: ["mcp-clients"],
  teamAgents: (team: string) => ["team", team, "agents"],
  /** A workspace's recipes (the list), or one recipe by name; `["recipes", workspace]` is the prefix of both. */
  recipes: (workspace: string, name?: string) =>
    name ? (["recipes", workspace, name] as const) : (["recipes", workspace] as const),
  /** A workspace's policy; the prefix of its versions, tests and tags. */
  policy: (workspace: string) => ["policy", workspace],
  tags: (workspace: string) => ["policy", workspace, "tags"],
  githubStatus: ["github-status"],
  /** A tunnels page; `options` as tunnelsPageQuery takes them (lib/tunnels.ts). */
  tunnelsPage: (workspace: string, options: object) => ["tunnels", workspace, "page", options],
  /** A page of tunnels; `options` as publicationsQuery takes them (lib/tunnels.ts). */
  publications: (workspace: string, options: PublicationFilters) => ["tunnels", workspace, "all", options],
  /** How many tunnels ended; `options` as endedTunnelsQuery takes them (lib/tunnels.ts). */
  endedTunnels: (workspace: string, options: object) => ["tunnels", workspace, "ended", options],
  /** A config-sync status page; `options` as configStatusQuery takes them (lib/config-sync.ts). */
  configStatus: (options: { workspace: string; q?: string; state?: string; machine?: string; page?: number }) => [
    "config-sync",
    options,
  ],
  configRepositories: (page: number) => ["config-sync", "repositories", page] as const,
  /** `params`: the activity filter as its query string (lib/logs.ts activityParams). */
  activity: (params: string) => ["activity", params],
  machineOverview: ["machines", "overview"],
  /** One page of a workspace's services (or of one machine's); `["services"]` is the prefix of every list and host. */
  services: (workspace: string, machineId: string | undefined, q: string, page: number) =>
    ["services", workspace, "list", machineId ?? "all", q, page] as const,
  /** What a machine's last scan found on its network, with the selected workspace's published names. */
  discovered: (workspace: string, machineId: string) => ["discovered", workspace, machineId] as const,
  workspaceDomains: (workspace: string) => ["workspace-domains", workspace] as const,
  /** A team with its members, grants and machines (lib/teams.ts teamQuery). */
  team: (team: string) => ["team", team] as const,
  teamInvitations: (team: string) => ["team-invitations", team] as const,
  /** Team invitations sent to you. */
  myInvitations: ["my-invitations"] as const,
  /** Your own regions; `scope` is "account:" or "team:<id>" (lib/network.ts scopeOf). */
  regions: (scope: string) => ["selfhost", "regions", scope] as const,
  machine: (id: string) => ["machines", "one", id],
  /** One terminal with its sharing (lib/terminal/queries.ts). */
  terminal: (id: string) => ["terminal-sessions", id] as const,
  tunnel: (id: string) => ["tunnel", id] as const,
  tunnelRoutes: (id: string) => ["tunnel", id, "routes"] as const,
  /** The last change the server told of (lib/presence-live.ts). */
  presence: ["machines", "events"],
  machineSummary: (workspace: string) => ["machines", workspace, "summary"],
  /** One page of a workspace's terminals: open or closed, search, page, machine. */
  terminalPage: (options: { workspace: string; closed: boolean; q: string; page: number; machine?: string }) =>
    ["terminal-sessions", "page", options] as const,
} as const

/**
 * placeholderData for a workspace's paged lists: keeps the last page on screen while paging or
 * searching, but never across workspaces (the workspace is each such key's second part), so a
 * switch never shows the other workspace's rows.
 */
export const keepWithinWorkspace =
  (workspace: string) =>
  <T>(previous: T | undefined, previousQuery?: { queryKey: readonly unknown[] }) =>
    previousQuery?.queryKey[1] === workspace ? previous : undefined
