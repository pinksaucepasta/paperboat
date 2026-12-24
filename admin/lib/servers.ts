import type { Schemas } from "@/lib/api"

export type Node = Schemas["OperatorNode"]
export type Installation = Schemas["SelfhostInstallation"]

/** One of our servers. It does two jobs (tunnels, and connections that can't be direct), which the API lists one by one. */
export type Server = { host: string; name: string; nodes: Node[]; installations: Installation[] }

/** The servers behind the two lists: what shares an address is one server. */
export function serversOf(nodes: Node[], installations: Installation[]): Server[] {
  const servers = new Map<string, Server>()
  const at = (host: string) => {
    const found = servers.get(host) ?? { host, name: host, nodes: [], installations: [] }
    servers.set(host, found)
    return found
  }
  for (const node of nodes) at(node.endpoint_host).nodes.push(node)
  for (const installation of installations) at(installation.endpoint_host).installations.push(installation)
  for (const server of servers.values()) server.name = server.nodes.find((n) => n.site)?.site || server.installations[0]?.name || server.host
  return [...servers.values()].sort((a, b) => a.name.localeCompare(b.name) || a.host.localeCompare(b.host))
}

const out = (n: Node) => n.state === "draining" || (n.state === "offline" && !n.ready)

export type ServerState = "running" | "busy" | "emptying" | "out" | "down" | "adding"
export function stateOf({ nodes }: Server): ServerState {
  if (nodes.length === 0) return "adding"
  if (nodes.every(out)) return nodes.some((n) => n.carriers > 0) ? "emptying" : nodes.some((n) => n.state === "draining") ? "out" : "down"
  if (nodes.some((n) => !n.ready)) return "down"
  return nodes.some((n) => n.in_rotation === false) ? "busy" : "running"
}

export const stateNames: Record<ServerState, string> = {
  running: "Running",
  busy: "Busy, takes no new machines",
  emptying: "Being emptied",
  out: "Out of service",
  down: "Not answering",
  adding: "Being added",
}

const steps: Record<string, string> = {
  requested: "waiting for the server",
  downloading: "downloading",
  verifying: "checking the signature",
  swapping: "keeping the old version",
  checking: "installing",
}

/** How its last update goes or went, or the version that waits for it. */
export function updateOf({ installations, nodes }: Server): { version: string; note?: string; bad?: boolean; available?: string; running: boolean } {
  const update = installations.find((i) => i.update)?.update
  const available = installations.find((i) => i.update_available)?.update_available
  const version = nodes.find((n) => n.version)?.version || installations.find((i) => i.version)?.version || ""
  const running = Boolean(update && update.state in steps)
  if (update && running) return { version, running, note: `Updating to ${update.target_version}: ${steps[update.state]}` }
  if (update && update.state !== "succeeded" && update.target_version !== version) return { version, running, available, bad: true, note: `Update to ${update.target_version} ${update.state === "rolled_back" ? "was undone" : "failed"}` }
  if (installations.some((i) => i.update_required)) return { version, running, available, bad: true, note: "Too old, must update" }
  return { version, running, available, note: available && `${available} is out` }
}

export const sum = (nodes: Node[], of: (n: Node) => number | undefined) => nodes.reduce((total, n) => total + (of(n) ?? 0), 0)
export const highest = (nodes: Node[], of: (n: Node) => number | undefined) => {
  const values = nodes.map(of).filter((v): v is number => v !== undefined)
  return values.length ? Math.max(...values) : undefined
}

export const slug = (text: string) =>
  text
    .normalize("NFKD")
    .replaceAll(/\p{M}/gu, "")
    .toLowerCase()
    .replaceAll(/[^a-z0-9]+/g, "-")
    .replaceAll(/^-+|-+$/g, "")

/** The next free name for a server of this region in that city: helsinki-1, helsinki-2. */
export function serverLabel(region: string, city: string, servers: Server[]): string {
  const base = slug(city)
  let n = 1
  while (servers.some((s) => s.host.startsWith(`${region}-${base}-${n}.`))) n++
  return base && `${base}-${n}`
}

/** The one command for the new server. Its name in the DNS is <region>-<label>.<domain>, which the server publishes and insists on. */
export const installCommand = (o: Schemas["SelfhostInstallOptions"], region: string, label: string) =>
  [`curl -fsSL ${o.installer_url} | ${o.version ? `PB_VERSION=${o.version} ` : ""}sh -s --`, "--both", `--endpoint-host ${region}-${label}.${o.node_domain}`, `--region ${region}`, `--name ${label}`, ...o.server_flags].join(" ")

/** The command for another server of the control plane itself; it prints an address and a code, and waits. */
export const mainCommand = (region: string, number: string, host: string) =>
  `paperboat-server enroll-node -region ${region} -instance slot-${number.padStart(2, "0")} -host ${host} -config-out /etc/paperboat/node.json`
