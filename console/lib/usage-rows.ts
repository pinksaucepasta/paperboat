import { trafficBreakdown, type TrafficSource, type Usage } from "@/lib/api"

export type UsageRow = {
  key: string
  name: string
  detail: string
  href?: string
  paths: { mode: string; upload_bytes: number; download_bytes: number }[]
  up: number
  down: number
}

/** The ranked rows: one per machine on the workspace page, one per resource on a machine's tab; with a source, only its traffic. */
export function usageRows(
  usage: Usage,
  perMachine: boolean,
  source: TrafficSource,
  kindLabels: Record<string, string>,
): UsageRow[] {
  const rows = new Map<string, UsageRow>()
  for (const resource of usage.resources) {
    const { upload, download } = trafficBreakdown({ ...resource, by_path: resource.paths }, source)
    if (source !== "all" && !upload && !download) continue
    const removed = perMachine && !resource.machine_id
    const tunnelName = removed && resource.resource_kind === "tunnel" ? resource.resource_name : ""
    const key = perMachine
      ? resource.machine_id || (tunnelName ? `tunnel:${resource.resource_id}` : "removed")
      : `${resource.resource_kind}:${resource.resource_id}:${resource.resource_route_id ?? ""}`
    const row = rows.get(key) ?? {
      key,
      name: perMachine
        ? resource.machine_name || resource.machine_id || tunnelName || "Removed machine"
        : resource.resource_kind === "route"
          ? "Removed machine"
          : resource.resource_name || resource.resource_id,
      detail: perMachine ? "" : (kindLabels[resource.resource_kind] ?? "Other"),
      href:
        perMachine && resource.machine_id ? `/machines/${encodeURIComponent(resource.machine_id)}/usage` : undefined,
      paths: [],
      up: 0,
      down: 0,
    }
    row.paths.push(...resource.paths.filter((path) => source === "all" || path.hosting === source))
    row.up += upload
    row.down += download
    rows.set(key, row)
  }
  return [...rows.values()].sort((a, b) => b.up + b.down - (a.up + a.down))
}
