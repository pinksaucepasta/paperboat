import type { Schemas } from "@/lib/api"
import { updateSteps, updating } from "@/lib/selfhost"

export type Node = Schemas["OperatorNode"]
export type SelfhostServer = Schemas["SelfhostServer"]

/** A row of a region: a node added with its install command, or nodes of no such server, one row per address. */
export type Server = { key: string; host: string; name: string; nodes: Node[]; server?: SelfhostServer }

/** A server's two jobs are two nodes, named by its `node_ids`; what is left shares an address. */
export function serversOf(nodes: Node[], servers: SelfhostServer[]): Server[] {
  const taken = new Set<string>()
  const rows: Server[] = servers.map((server) => {
    const own = nodes.filter((n) => server.node_ids?.includes(n.id))
    for (const n of own) taken.add(n.id)
    return {
      key: server.server_id,
      host: own[0]?.endpoint_host || server.address,
      name: server.name,
      nodes: own,
      server,
    }
  })
  const rest = new Map<string, Node[]>()
  for (const n of nodes) if (!taken.has(n.id)) rest.set(n.endpoint_host, [...(rest.get(n.endpoint_host) ?? []), n])
  for (const [host, own] of rest) rows.push({ key: host, host, name: host, nodes: own })
  return rows.sort((a, b) => a.name.localeCompare(b.name) || a.host.localeCompare(b.host))
}

const roleOf = (n: Node) => (n.roles.includes("relay") ? "relay" : "tunnels")

/** Its nodes without those of a role that is switched off: they are drained on purpose. */
export const onNodes = ({ nodes, server }: Server) => (server ? nodes.filter((n) => server[roleOf(n)].on) : nodes)

const out = (n: Node) => n.state === "draining" || (n.state === "offline" && !n.ready)

export type ServerState = "running" | "busy" | "emptying" | "out" | "down" | "adding" | "off"
export function stateOf(row: Server): ServerState {
  if (row.nodes.length === 0) return "adding"
  const nodes = onNodes(row)
  if (nodes.length === 0) return "off"
  if (nodes.every(out))
    return nodes.some((n) => n.carriers > 0) ? "emptying" : nodes.some((n) => n.state === "draining") ? "out" : "down"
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
  off: "Turned off",
}

/** How its last update goes or went, or the version that waits for it. */
export function updateOf({ server, nodes }: Server): {
  version: string
  note?: string
  bad?: boolean
  available?: string
  running: boolean
} {
  const update = server?.update
  const available = server?.update_available
  const version = nodes.find((n) => n.version)?.version || server?.version || ""
  const running = Boolean(server && updating(server))
  if (update && running)
    return {
      version,
      running,
      note: `Updating to ${update.target_version}: ${(updateSteps[update.state] ?? update.state).replace("the server", "the node")}`,
    }
  if (update && update.state !== "succeeded" && update.target_version !== version)
    return {
      version,
      running,
      available,
      bad: true,
      note: `Update to ${update.target_version} ${update.state === "rolled_back" ? "was undone" : "failed"}`,
    }
  if (server?.update_required) return { version, running, available, bad: true, note: "Too old, must update" }
  return { version, running, available, note: available && `${available} is out` }
}

export const sum = (nodes: Node[], of: (n: Node) => number | undefined) =>
  nodes.reduce((total, n) => total + (of(n) ?? 0), 0)
export const highest = (nodes: Node[], of: (n: Node) => number | undefined) => {
  const values = nodes.map(of).filter((v): v is number => v !== undefined)
  return values.length ? Math.max(...values) : undefined
}

/** Whether a control-plane server number matches the server's slot-01 to slot-64 rule. */
export const validServerNumber = (value: string) => /^\d{1,2}$/.test(value) && Number(value) >= 1 && Number(value) <= 64

/** The command for another server of the control plane itself; it prints an address and a code, and waits. */
export const mainCommand = (region: string, number: string, host: string) =>
  `paperboat-server enroll-node -region ${region} -instance slot-${number.padStart(2, "0")} -host ${host} -config-out /etc/paperboat/node.json`

/** What stops when the only node goes; machines talk to each other directly where their networks let them. */
export const nothingElse =
  "Nothing else can take over: tunnels and browser terminals stop, and machines that can’t reach each other directly lose their connection. The console, this panel and sign-in keep working."
