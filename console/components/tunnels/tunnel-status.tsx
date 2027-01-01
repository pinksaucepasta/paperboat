"use client"

import { HoverTip } from "@/components/hover-tip"
import { ended, isTemporary, type Tunnel } from "@/lib/tunnels"
import { formatRelative } from "@/lib/format"
import { StatusDot } from "@/components/status-dot"

/** Whether a tunnel ended by itself, was deleted, or a temporary one was stopped. */
export const isOver = (tunnel: Tunnel, now: number) =>
  isTemporary(tunnel)
    ? ended(tunnel, now)
    : tunnel.desired_state === "deleted" ||
      tunnel.summary_code === "expired" ||
      (Boolean(tunnel.expires_at) && Date.parse(tunnel.expires_at!) <= now)

/** When an ended tunnel did. A temporary one past its end that the server has not closed yet: at its last renewal. */
export const endedAt = (tunnel: Tunnel) =>
  isTemporary(tunnel)
    ? (tunnel.lease.ended_at ?? tunnel.lease.last_renewed_at)
    : (tunnel.expires_at ?? tunnel.updated_at)

/**
 * When it ends by itself, or ended: "ends in 2 hours". A temporary tunnel without a time limit lives until it is stopped
 * (its lease deadline is only how long it outlives a machine that went silent, and is renewed all the time); a lasting one
 * says nothing.
 */
export function endsLabel(tunnel: Tunnel, now: number): string | undefined {
  if (isOver(tunnel, now)) return `ended ${formatRelative(endedAt(tunnel), now)}`
  if (tunnel.expires_at) return `ends ${formatRelative(tunnel.expires_at, now)}`
  return tunnel.lease && "until stopped"
}

/**
 * A tunnel's state in a few words, from what the list already carries: whether it's paused,
 * and the server's summary of its health (the same codes `/status` expands on).
 */
export function tunnelState(tunnel: Tunnel): { healthy: boolean; label: string } {
  if (tunnel.paused_by_plan) return { healthy: false, label: "Paused: over the Free plan’s limit" }
  if (tunnel.desired_state === "paused") return { healthy: false, label: "Paused" }
  switch (tunnel.summary_code) {
    case "ready":
      return { healthy: true, label: "Live" }
    case "pending":
      return { healthy: false, label: "Connecting" }
    case "connecting": // a temporary one
      return { healthy: false, label: "Starting" }
    case "connector_offline":
      return { healthy: false, label: "Offline" }
    case "origin_unavailable":
      return { healthy: false, label: "App not responding" }
    case "owner_disconnected":
      return { healthy: false, label: "Machine disconnected" }
    case "route_unavailable":
    case "origin_unreachable":
      return { healthy: false, label: "Can’t reach the service" }
    case "service_unavailable":
      return { healthy: false, label: "Closed: no access to its app or device" }
    case "address_pending":
      return { healthy: false, label: "Address not ready yet" }
    case "region_down":
      return { healthy: false, label: "Region is down" }
    case "custom_domain_required":
      return { healthy: false, label: "Needs a domain" }
    case "paused": // a temporary one
      return { healthy: false, label: "Paused" }
    case "stopped":
    case "deleted":
    case "expired":
      return { healthy: false, label: "Ended" }
    default:
      // A state this console doesn't know yet: plain words, never the server's code.
      return { healthy: false, label: "Not ready" }
  }
}

/** States the dot says by itself; the others say what is wrong, so their words are written out too. */
const quiet = new Set(["Live", "Connecting", "Starting", "Paused", "Ended", "Not ready"])

const stateOf = (tunnel: Tunnel, over: boolean) => (over ? { healthy: false, label: "Ended" } : tunnelState(tunnel))

/** The dot behind a tunnel's name. */
export function TunnelDot({ tunnel, over }: { tunnel: Tunnel; over: boolean }) {
  const { healthy, label } = stateOf(tunnel, over)
  return (
    <HoverTip
      label={label}
      content={<StatusDot online={healthy} warn={!["Paused", "Ended", "Offline"].includes(label)} />}
    />
  )
}

/** The words the dot can't say, or none. `named` where there is room for which region is down. */
export function tunnelWords(tunnel: Tunnel, over: boolean, named?: boolean) {
  const { label } = stateOf(tunnel, over)
  if (quiet.has(label)) return undefined
  return named && tunnel.summary_code === "region_down" && tunnel.region?.name
    ? `The region ${tunnel.region.name} is down`
    : label
}

/** Status column text: never empty. Problem first, then end time, then one-word state from stateOf (the dot's source). */
export function tunnelStatusCell(tunnel: Tunnel, now: number): string {
  const over = isOver(tunnel, now)
  const problem = tunnelWords(tunnel, over)
  if (problem) return problem
  const ends = endsLabel(tunnel, now)
  if (ends) return ends
  const state = stateOf(tunnel, over)
  return state.healthy ? "Healthy" : state.label
}
