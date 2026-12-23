"use client"

import { isTemporary, type TemporaryTunnel, type Tunnel } from "@/lib/tunnels"
import { formatRelative } from "@/lib/format"
import { StatusDot } from "@/components/machine-status"

/** Stopped, expired, owner lost (`owner_disconnected` is terminal), past its deadline, or the server says its lease ended. */
export const ended = ({ lease, expires_at }: TemporaryTunnel, now: number) =>
  lease.endpoint_state === "ended" ||
  lease.state === "expired" ||
  lease.state === "stopped" ||
  lease.state === "owner_disconnected" ||
  Date.parse(expires_at ?? lease.deadline) < now

/** When an ended temporary tunnel stopped: its last renewal. */
export const endedAt = (tunnel: TemporaryTunnel) => tunnel.lease.last_renewed_at

/**
 * When it ends by itself, or ended: "ends in 2 hours". A temporary tunnel without a time limit lives until it is stopped
 * (its lease deadline is only how long it outlives a machine that went silent, and is renewed all the time); a lasting one
 * says nothing.
 */
export function endsLabel(tunnel: Tunnel, now: number): string | undefined {
  if (isTemporary(tunnel) && ended(tunnel, now)) return `ended ${formatRelative(endedAt(tunnel), now)}`
  if (tunnel.expires_at) return `${Date.parse(tunnel.expires_at) < now ? "ended" : "ends"} ${formatRelative(tunnel.expires_at, now)}`
  return tunnel.lease && "until stopped"
}

/**
 * A tunnel's state in a few words, from what the list already carries: whether it's paused,
 * and the server's summary of its health (the same codes `/status` expands on).
 */
export function tunnelState(tunnel: Tunnel): { healthy: boolean; label: string } {
  if (tunnel.desired_state === "paused") return { healthy: false, label: "Paused" }
  switch (tunnel.summary_code) {
    case "ready":
      return { healthy: true, label: "Live" }
    case "pending":
      return { healthy: false, label: "Connecting" }
    case "route_unavailable":
    case "origin_unreachable":
      return { healthy: false, label: "Can’t reach the service" }
    case "address_pending":
      return { healthy: false, label: "Checking the server’s address" }
    case "region_down":
      return { healthy: false, label: "Region is down" }
    case "custom_domain_required":
      return { healthy: false, label: "Needs a domain" }
    case "expired":
    case "tunnel_expired":
      return { healthy: false, label: "Ended" }
    default:
      // A state this console doesn't know yet: plain words, never the server's code.
      return { healthy: false, label: "Not ready" }
  }
}

/**
 * Whether a temporary tunnel answers. The address only works once the edge route and the machine's
 * connection are both ready, and then only while the app on the machine is listening.
 */
function temporaryState({ lease }: TemporaryTunnel): { healthy: boolean; label: string } {
  if (lease.state === "owner_disconnected") return { healthy: false, label: "Machine disconnected" }
  if (lease.state === "origin_unavailable") return { healthy: false, label: "App not responding" }
  if (lease.state !== "ready") return { healthy: false, label: "Starting" }
  if (lease.edge_state === "down" || lease.edge_state === "degraded") return { healthy: false, label: "Edge trouble" }
  return { healthy: true, label: "Live" }
}

function Status({ healthy, label }: { healthy: boolean; label: string }) {
  return (
    <span className="flex items-center gap-2">
      <StatusDot online={healthy} />
      {label}
    </span>
  )
}

/** `named` where there is room for which region is down. */
export const TunnelStatus = ({ tunnel, named }: { tunnel: Tunnel; named?: boolean }) => {
  const { healthy, label } = tunnelState(tunnel)
  const region = named && tunnel.desired_state !== "paused" && tunnel.summary_code === "region_down" && tunnel.region?.name
  return <Status healthy={healthy} label={region ? `The region ${region} is down` : label} />
}
export const TemporaryStatus = ({ tunnel }: { tunnel: TemporaryTunnel }) => <Status {...temporaryState(tunnel)} />
/** The status of a temporary tunnel that is over. */
export const EndedStatus = () => <Status healthy={false} label="Ended" />
