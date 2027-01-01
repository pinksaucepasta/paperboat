import type { components } from "@/lib/api-schema"

type Machine = components["schemas"]["MainServer"]
type MainServers = components["schemas"]["MainServers"]
type PartKind = Machine["parts"][number]
type OpenProblem = Machine["open_problems"][number]

export const partNames: Record<PartKind, string> = {
  server: "Server",
  console: "Console",
  admin: "Admin panel",
  database: "Database",
  storage: "File storage",
  tracker: "Error tracker",
  node: "Tunnels and relay",
  watcher: "Watcher",
}

// Order for the Overview Servers panel; "node" lives under Regions.
const overviewOrder = ["server", "database", "console", "admin", "storage", "tracker", "watcher"] as const
const levelRank: Record<OpenProblem["level"], number> = { now: 0, today: 1, later: 2 }

export type ServicePart = {
  key: string
  name: string
  note?: string
  state: string
  tone: "ok" | "now" | "today" | "later"
  href: string
}

/** The share of the fullest disk, which is the one that stops the machine. */
export function fullestDisk(disks: Machine["disks"]) {
  const shares = disks.filter((disk) => disk.bytes > 0).map((disk) => disk.used_bytes / disk.bytes)
  return shares.length > 0 ? `${Math.round(Math.max(...shares) * 100)}%` : "Unknown"
}

/** "Server, console, admin panel": a capital to start with, the rest as in a sentence. */
export const runs = (parts: Machine["parts"]) =>
  parts.map((part, index) => (index ? partNames[part].toLowerCase() : partNames[part])).join(", ")

/** "Server, database, console, watcher": a machine’s parts as Servers on Overview names them. */
export const serviceRuns = (parts: Machine["parts"]) => runs(overviewOrder.filter((part) => parts.includes(part)))

/** Open problems ordered worst first, keeping the server's order for ties. */
export const sortedProblems = (problems: OpenProblem[]) =>
  problems.toSorted((a, b) => levelRank[a.level] - levelRank[b.level])

/** A machine's worst open problem in words, with "+N more" when there are others. */
export function machineProblemState(
  problems: OpenProblem[],
): { state: string; tone: OpenProblem["level"] } | undefined {
  const ordered = sortedProblems(problems)
  const worst = ordered[0]
  if (!worst) return undefined
  const more = ordered.length - 1
  return {
    state: more > 0 ? `${worst.title}, +${more} more` : worst.title,
    tone: worst.level,
  }
}

/**
 * One row per machine that runs this installation, plus any database or storage elsewhere.
 * A machine that only watches or only runs a node is omitted (nodes live under Regions).
 * Falls back to the server status row only when no machine reports running the server.
 */
export function serviceMachines(own: MainServers, server: ServicePart): ServicePart[] {
  const out: ServicePart[] = []
  if (!own.machines.some((m) => m.parts.includes("server"))) out.push(server)
  for (const m of own.machines) {
    const note = serviceRuns(m.parts)
    if (!m.parts.some((part) => part !== "watcher" && part !== "node")) continue
    const problem = machineProblemState(m.open_problems)
    const [state, tone] = m.silent
      ? (["Not answering", "now"] as const)
      : m.parts.includes("server") && server.tone !== "ok"
        ? ([server.state, server.tone] as const)
        : problem
          ? ([problem.state, problem.tone] as const)
          : (["Running", "ok"] as const)
    out.push({
      key: m.machine_id,
      name: m.name,
      note,
      href: `/servers?machine=${encodeURIComponent(m.machine_id)}`,
      state,
      tone,
    })
  }
  for (const away of own.elsewhere) {
    out.push({
      key: `elsewhere:${away.kind}`,
      name: partNames[away.kind],
      note: away.address,
      href: "/servers",
      state: away.reachable ? "Reachable" : "Not reachable",
      tone: away.reachable ? "ok" : "now",
    })
  }
  return out
}
