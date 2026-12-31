/*
 * A server added with one install command (an owner's own, or a node for everyone): what the console and the admin panel share.
 * The types are the part of the API's SelfhostServer these pages read; each app passes its generated ones in.
 */

export type Role = "tunnels" | "relay"

type ServerRole = { on: boolean; ready: boolean; until?: string }

export type ServerPort = {
  protocol: "tcp" | "udp"
  ports: string
  use:
    | "pairing"
    | "https"
    | "http3"
    | "http"
    | "carrier"
    | "tcp_tunnels"
    | "udp_tunnels"
    | "relay"
    | "relay_address"
    | "relay_web"
  state?: "open" | "closed"
}

export type ServerPorts = { rules: ServerPort[]; checked_at?: string; checking: boolean; firewall?: string }

export type Server = {
  server_id: string
  id: string
  name: string
  region: string
  address: string
  paired: boolean
  tunnels: ServerRole
  relay: ServerRole
  ports: ServerPorts
  last_seen_at?: string
  version?: string
  update_available?: string
  update_required?: string
  update?: { state: string; target_version: string; updated_at: string; detail?: string; support_reference?: string }
}

export type Join = {
  join_id: string
  expires_at: string
  server_id?: string
  failure?: string
  command?: string
  /** What differs for this node, such as that it will run a relay only. */
  notice?: string
  /** Set while a needed port is closed, where a server is added only once they answer. */
  ports?: ServerPorts
}

/** Where the shared pages read and write: the app's own API behind them. */
export type Selfhost = {
  manage: boolean
  useServers: () => Server[] | undefined
  /** The ports of a server that runs both, before there is one. */
  usePorts: () => ServerPort[] | undefined
  useJoin: (joinId: string) => Join | undefined
  /** What stops or takes over when `server` no longer runs a role; undefined: nothing to ask about. */
  useOutage: (server: Server, servers: Server[]) => (role: Role) => string | undefined
  createJoin: (input: { region: string; node_id: string; name: string }) => Promise<Join>
  change: (server: Server, change: { name?: string; tunnels?: boolean; relay?: boolean }) => Promise<unknown>
  checkPorts: (server: Server) => Promise<unknown>
  update: (server: Server) => Promise<unknown>
  refresh: () => Promise<unknown>
}

/** A node ID as it is typed, behind the region part of the address. */
export const validNodeId = (prefix: string, id: string) =>
  !id.startsWith("-") && id !== prefix && !id.startsWith(`${prefix}-`) && validRegionId(`${prefix}-${id}`)
export const validRegionId = (id: string) => /^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$/.test(id)

/** An update the server is still running (it reports each step). */
export const updating = (server: Server) =>
  Boolean(server.update && !["succeeded", "rolled_back", "failed"].includes(server.update.state))

/** Something about the server changes by itself soon. */
export const settling = (server: Server) =>
  updating(server) || server.ports.checking || Boolean(server.tunnels.until ?? server.relay.until)

/** The ports that must be open and are not. */
export const closedPorts = (ports: ServerPort[]) => ports.filter((port) => port.state === "closed")

/** The ports of one protocol on one line, ascending, neighbours joined: "443, 7273-7275, 10000-59999". */
export function portList(ports: ServerPort[]) {
  const ranges = ports
    .map((port) => port.ports.split("-").map(Number))
    .map(([from, to = from]) => [from, to])
    .sort((a, b) => a[0] - b[0])
  const joined: number[][] = []
  for (const [from, to] of ranges) {
    const last = joined.at(-1)
    if (last && from <= last[1] + 1) last[1] = Math.max(last[1], to)
    else joined.push([from, to])
  }
  return joined.map(([from, to]) => (from === to ? `${from}` : `${from}-${to}`)).join(", ")
}

/** The command that lets a server's ports in with ufw. */
export function ufwLine(ports: ServerPort[]) {
  const rule = (protocol: string) => {
    const open = [
      ...new Set(ports.filter((port) => port.protocol === protocol).map((port) => port.ports.replace("-", ":"))),
    ]
    return open.length ? [`sudo ufw allow proto ${protocol} to any port ${open.join(",")}`] : []
  }
  return [...rule("tcp"), ...rule("udp")].join(" && ")
}

export const updateSteps: Record<string, string> = {
  requested: "waiting for the node to check in",
  downloading: "downloading",
  verifying: "verifying the signed release",
  swapping: "keeping the current version",
  checking: "installing and checking health",
}

export type ServerStatus = { ok: boolean; warn?: boolean; bad?: boolean; label: string; detail?: string }

/** The one status a server shows. `warn` marks one that serves but needs a look, `bad` one that does not; `detail` is the reason. */
export function serverState(server: Server, now: number): ServerStatus {
  if (!server.paired) return { ok: false, label: "Not finished. Run its install command again, or remove it." }
  const update = server.update
  if (update && updating(server)) {
    return {
      ok: false,
      warn: true,
      label: `Updating to ${update.target_version}: ${updateSteps[update.state] ?? update.state}`,
    }
  }
  // A failed update stays shown for a day, with the reason and its support reference.
  if (update && update.state !== "succeeded" && now - Date.parse(update.updated_at) < 86_400_000)
    return {
      ok: false,
      warn: true,
      label: update.state === "rolled_back" ? "Update rolled back" : "Update failed",
      detail: `${update.detail ?? ""}${update.support_reference ? ` Support reference ${update.support_reference}.` : ""}`,
    }
  if (server.update_required) return { ok: false, warn: true, label: "Update required", detail: server.update_required }
  if (server.tunnels.until ?? server.relay.until)
    return {
      ok: false,
      warn: true,
      label: server.tunnels.until ? "Moving its tunnels away" : "Moving its relayed connections away",
    }
  const wanted = [server.tunnels, server.relay].filter((role) => role.on)
  if (!wanted.length) return { ok: false, label: "Turned off" }
  const ready = wanted.filter((role) => role.ready)
  if (!ready.length) return { ok: false, bad: true, label: "Not ready" }
  if (ready.length < wanted.length)
    return { ok: false, warn: true, label: server.tunnels.ready ? "Relay not ready" : "Tunnels not ready" }
  const closed = closedPorts(server.ports.rules).length
  if (closed) return { ok: false, warn: true, label: closed === 1 ? "1 port is closed" : `${closed} ports are closed` }
  return { ok: true, label: "Ready" }
}

/** What a region needs: turned off, without nodes, all nodes ready, some ready, or none ready. */
export type RegionState = "ready" | "degraded" | "not_ready" | "no_nodes" | "off"

export const regionStateLabel: Record<RegionState, string> = {
  ready: "Ready",
  degraded: "Degraded",
  not_ready: "Not ready",
  no_nodes: "No nodes",
  off: "Off",
}

export function regionState({
  enabled = true,
  total,
  ready,
}: {
  enabled?: boolean
  total: number
  ready: number
}): RegionState {
  if (!enabled) return "off"
  if (total === 0) return "no_nodes"
  if (ready >= total) return "ready"
  return ready === 0 ? "not_ready" : "degraded"
}
