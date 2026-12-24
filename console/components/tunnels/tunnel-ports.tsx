"use client"

import { PencilSimpleIcon, PowerIcon, TrashIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { deleteRoute, originLabel, patchRoute, tunnelKeys, type Tunnel, type TunnelRoute } from "@/lib/tunnels"
import { CopyText, wholeAddress } from "@/components/copy-button"
import { errorToast } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { RowMenus } from "@/components/row-menus"
import { Section } from "@/components/section"
import { AddressText } from "@/components/tunnels/link-page"
import { isPortRoute, publicPort } from "@/components/tunnels/port-service"
import { RouteDialog, RouteLine } from "@/components/tunnels/tunnel-hostnames"
import { Button } from "@/components/button"

/** A TCP or UDP port of a tunnel; `udp` is the same port over UDP too, and what is done to the row is done to both. */
type PortRow = { route: TunnelRoute; udp?: TunnelRoute }

/** The tunnel's ports, TCP and UDP at one address that lead to one service as one. */
export function portRows(routes: TunnelRoute[]): PortRow[] {
  const ports = routes.filter(isPortRoute).sort((a, b) => a.priority - b.priority)
  const twin = (tcp: TunnelRoute, udp: TunnelRoute) =>
    tcp.protocol === "tcp" &&
    udp.protocol === "udp" &&
    portAddress(tcp) === portAddress(udp) &&
    tcp.origin.address === udp.origin.address &&
    tcp.desired_state === udp.desired_state
  return ports
    .filter((route) => !ports.some((tcp) => twin(tcp, route)))
    .map((route) => ({ route, udp: ports.find((udp) => twin(route, udp)) }))
}

/** Where a port is reached, an IPv6 address in brackets; nothing for a private one, or while its region has no checked address. */
export function portAddress(route: TunnelRoute) {
  const [host, port] = [route.host_match.hostname, publicPort(route)]
  return host && port ? `${host.includes(":") && !host.startsWith("[") ? `[${host}]` : host}:${port}` : ""
}

/** What a port leads to on the machine. */
export const portService = ({ route, udp }: PortRow) =>
  originLabel(route.origin)
    .replace(/^tcp:\/\//, udp ? "TCP + UDP " : "TCP ")
    .replace(/^udp:\/\//, "UDP ")

/** The ports of a tunnel that has more than one address: a website and a port, or several ports. */
export function TunnelPorts({ tunnel, rows }: { tunnel: Tunnel; rows: PortRow[] }) {
  return (
    <Section title="TCP and UDP">
      {rows.map((row) => (
        <Port key={row.route.id} tunnel={tunnel} {...row} />
      ))}
    </Section>
  )
}

function Port({ tunnel, route, udp }: PortRow & { tunnel: Tunnel }) {
  const queryClient = useQueryClient()
  const [editing, setEditing] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const off = route.desired_state === "disabled"
  const address = portAddress(route)
  const name = address || (route.protocol === "tcp_private" ? "Opened with pb" : "No address")
  const protocol = udp ? "TCP + UDP" : route.protocol === "udp" ? "UDP" : "TCP"
  // UDP first: when the server refuses it, nothing has changed yet.
  const both = udp ? [udp, route] : [route]
  // Also after an error: one of the two may have changed.
  const onSettled = () => queryClient.invalidateQueries({ queryKey: tunnelKeys.routes(tunnel.id) })
  const toggle = useMutation({
    mutationFn: async () => {
      for (const each of both) await patchRoute(each, { desired_state: off ? "active" : "disabled" })
    },
    onSettled,
    onError: (error) => errorToast("Couldn’t change the port", error),
  })
  return (
    <RowMenus
      label={`Actions for ${name} (${protocol})`}
      entries={[
        { kind: "item", label: "Edit…", icon: PencilSimpleIcon, onSelect: () => setEditing(true) },
        { kind: "item", label: off ? "Turn on" : "Turn off", icon: PowerIcon, onSelect: () => toggle.mutate() },
        { kind: "separator" },
        { kind: "item", label: "Remove port", icon: TrashIcon, destructive: true, onSelect: () => setDeleting(true) },
      ]}
      row={(actions) => (
        <RouteLine
          address={
            address ? (
              <CopyText value={address} className={wholeAddress}>
                <AddressText value={address} />
              </CopyText>
            ) : (
              name
            )
          }
          off={off}
          phoneBadge={protocol}
          service={portService({ route, udp })}
          actions={actions}
        />
      )}
      dialogs={
        <>
          {editing && (
            <RouteDialog tunnel={tunnel} managed="" route={route} udp={udp} onClose={() => setEditing(false)} />
          )}
          <ConfirmAction
            open={deleting}
            onOpenChange={setDeleting}
            title={`Remove ${name}?`}
            description={`It stops sending traffic to ${portService({ route, udp })}.`}
            action="Remove port"
            pending="Removing…"
            mutation={{
              mutationFn: async () => {
                for (const each of both) await deleteRoute(each)
              },
              onSettled,
            }}
          />
        </>
      }
    />
  )
}

/** Where a tunnel's only port leads, to be changed there: its address is on top of the page. */
export function PortTarget({ tunnel, row }: { tunnel: Tunnel; row: PortRow }) {
  const [editing, setEditing] = useState(false)
  return (
    <div className="flex min-w-0 items-center gap-1">
      <span className="min-w-0 wrap-anywhere">{portService(row)}</span>
      <Button
        variant="ghost"
        size="icon-lg"
        aria-label="Change where it leads"
        onClick={() => setEditing(true)}
        className="text-muted-foreground"
      >
        <PencilSimpleIcon className="size-4" />
      </Button>
      {editing && (
        <RouteDialog tunnel={tunnel} managed="" route={row.route} udp={row.udp} onClose={() => setEditing(false)} />
      )}
    </div>
  )
}
