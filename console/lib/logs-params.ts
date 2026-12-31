// The Logs filter model and the activity query string. No "use client": the Logs page reads its first
// activity page on the server (app/(console)/logs/page.tsx), so this module must run there too.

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
  recipes: "Recipes",
  team: "Team",
  agents: "AI agents",
  billing: "Billing",
  support: "Support",
  other: "Other",
  automatic: "Automatic and connections",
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
  private_udp: "Private UDP",
  inspector: "Inspector",
  recording: "Recording",
  config_compare: "Config sync",
  exit_node: "Exit node",
  files: "Files",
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
  /** One connection (its access session). */
  connection: string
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
  connection: "",
  q: "",
  protocol: "all",
}

/** What a list reads: the filters plus the workspace, the machine and the window resolved at a moment. */
export type LogScope = {
  workspace: string
  machineId?: string | null
  filters: LogFilters
  since?: string
  until?: string
}

/** The query string of the activity list and its export. */
export function activityParams({ workspace, machineId, filters, since, until }: LogScope): URLSearchParams {
  const params = new URLSearchParams({ workspace })
  if (machineId) params.set("machine_id", machineId)
  if (filters.member) params.set("actor", filters.member)
  if (filters.area !== "all") params.set("area", filters.area)
  if (filters.action) params.set("action", filters.action)
  if (filters.connection) params.set("access_session_id", filters.connection)
  if (filters.q) params.set("q", filters.q)
  if (filters.denied) params.set("result", "denied")
  if (since) params.set("since", since)
  if (until) params.set("until", until)
  return params
}

export const logPageSize = 50
