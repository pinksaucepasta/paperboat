"use client"

import { ApiError } from "@/lib/api"
import { type Tunnel, type TunnelRoute } from "@/lib/tunnels"
import { LinkLive } from "@/components/tunnels/link-live"
import { FieldLabel, Field } from "@/components/ui/field"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"

export type Service = "web" | "udp"

/** What listens on the port: a web app, or a UDP service such as a game server. */
export function ServiceChoice({ value, onChange }: { value: Service; onChange: (value: Service) => void }) {
  return (
    <Field className="gap-1.5">
      <FieldLabel>What to share</FieldLabel>
      <ToggleGroup
        value={[value]}
        onValueChange={(next) => next[0] && onChange(next[0] as Service)}
        variant="segmented"
      >
        <ToggleGroupItem value="web">Web app</ToggleGroupItem>
        <ToggleGroupItem value="udp">UDP service</ToggleGroupItem>
      </ToggleGroup>
      {value === "udp" && (
        <p className="text-xs text-muted-foreground">
          A game server, WireGuard, voice. Its address is open to everyone: anyone can
          send to it, whatever your workspace’s default access is.
        </p>
      )}
    </Field>
  )
}

/**
 * The server asks once before it shares a UDP service that is often abused to flood other people; its message is the
 * warning, and sending the same service again with `acknowledge_abuse_risk` is the yes.
 */
export const needsConfirmation = (error: unknown): error is ApiError =>
  error instanceof ApiError && error.code === "confirm_abused_service"

/** The public port of a TCP or UDP route; web and TLS passthrough share 443. */
export const publicPort = (route: TunnelRoute) =>
  route.public_udp_port ?? (route.protocol === "tcp" ? route.public_tcp_port : undefined)

/** A new UDP tunnel's address, a host name and port. */
export function UdpLive({ tunnel, waiting, onDone }: { tunnel: Tunnel; waiting?: string; onDone: () => void }) {
  return (
    <LinkLive
      label={tunnel.name}
      endpoint={tunnel.stable_endpoint}
      who="Anyone can send to it, over UDP."
      waiting={waiting}
      onDone={onDone}
    />
  )
}
