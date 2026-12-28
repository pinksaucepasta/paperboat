import type { components } from "@/lib/api-schema"

type Machine = components["schemas"]["MainServer"]
type MainServers = components["schemas"]["MainServers"]
type PartKind = Machine["parts"][number]

export const partNames: Record<PartKind, string> = {
  server: "Server",
  console: "Console",
  admin: "Admin panel",
  database: "Database",
  storage: "File storage",
  node: "Tunnels and relay",
  watcher: "Watcher",
}

// Service rows follow this fixed order; "node" (tunnels and relay) lives under Regions instead.
const serviceOrder = ["server", "database", "console", "admin", "storage", "mail", "watcher"] as const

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

/**
 * One row for each part of the installation that runs on a machine or elsewhere, in fixed order,
 * with its machines (and addresses) under it. A silent machine or unreachable address makes its
 * parts "Not answering". Tunnels and relay nodes are shown under Regions instead.
 */
export function serviceParts(own: MainServers, server: ServicePart, mail: ServicePart): ServicePart[] {
  const out: ServicePart[] = []
  for (const kind of serviceOrder) {
    if (kind === "mail") {
      out.push(mail)
      continue
    }
    const machines = own.machines.filter((m) => m.parts.includes(kind))
    const away = own.elsewhere.filter((e) => e.kind === kind)
    if (machines.length === 0 && away.length === 0) {
      if (kind === "server") out.push(server)
      continue
    }
    const target = machines.find((m) => m.silent) ?? machines.find((m) => m.problems > 0) ?? machines[0]
    const [state, tone] =
      machines.some((m) => m.silent) || away.some((e) => !e.reachable)
        ? (["Not answering", "now"] as const)
        : kind === "server" && server.tone !== "ok"
          ? ([server.state, server.tone] as const)
          : machines.some((m) => m.problems > 0)
            ? (["Has a problem", "today"] as const)
            : (["Running", "ok"] as const)
    out.push({
      key: kind,
      name: partNames[kind],
      note: [...machines.map((m) => m.name), ...away.map((e) => e.address)].filter(Boolean).join(", "),
      href: target ? `/servers?machine=${encodeURIComponent(target.machine_id)}` : "/servers",
      state,
      tone,
    })
  }
  return out
}
