"use client"

import type { Preview, Tunnel } from "@/lib/tunnels"
import { formatRelative } from "@/lib/format"
import { StatusDot } from "@/components/machine-status"

/** Stopped, expired, owner lost (`owner_disconnected` is terminal), past its deadline, or the server says its lease ended. */
export const ended = (preview: Preview, now: number) =>
  preview.endpoint_state === "ended" ||
  preview.state === "expired" ||
  preview.state === "stopped" ||
  preview.state === "owner_disconnected" ||
  Date.parse(preview.user_deadline ?? preview.lease_deadline) < now

/** When an ended preview stopped: its last renewal, or its deadline when it ran out. */
export const endedAt = (preview: Preview) =>
  preview.last_renewed_at ?? preview.user_deadline ?? preview.lease_deadline

/**
 * When it ends by itself, or ended: "ends in 2 hours". A preview without a time limit lives until it is stopped (its
 * lease deadline is only how long it outlives a machine that went silent, and is renewed all the time); a tunnel without
 * one says nothing.
 */
export function endsLabel(link: Preview | Tunnel, now: number): string | undefined {
  if (link.kind === "tunnel") {
    if (!link.expires_at) return
    return `${Date.parse(link.expires_at) < now ? "ended" : "ends"} ${formatRelative(link.expires_at, now)}`
  }
  if (ended(link, now)) return `ended ${formatRelative(endedAt(link), now)}`
  return link.user_deadline ? `ends ${formatRelative(link.user_deadline, now)}` : "until stopped"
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
 * Whether a preview answers. The address only works once the edge route and the machine's
 * connection are both ready, and then only while the app on the machine is listening.
 */
function previewState(preview: Preview): { healthy: boolean; label: string } {
  if (preview.state === "owner_disconnected") return { healthy: false, label: "Machine disconnected" }
  if (preview.state === "origin_unavailable") return { healthy: false, label: "App not responding" }
  if (preview.state !== "ready") return { healthy: false, label: "Starting" }
  if (preview.edge_state === "down" || preview.edge_state === "degraded") return { healthy: false, label: "Edge trouble" }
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
export const PreviewStatus = ({ preview }: { preview: Preview }) => <Status {...previewState(preview)} />
/** The status of a preview that is over. */
export const EndedStatus = () => <Status healthy={false} label="Ended" />
