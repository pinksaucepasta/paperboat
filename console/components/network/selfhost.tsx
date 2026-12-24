"use client"

import { useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { managesWorkspace, useApiQuery, type Workspace } from "@/lib/api"
import {
  changeServer,
  checkPorts,
  createJoin,
  edgePairQuery,
  joinQuery,
  poolQuery,
  portsQuery,
  refreshNetwork,
  removeServer,
  scopeOf,
  serversQuery,
  updateServer,
} from "@/lib/network"
import type { Role, Selfhost, Server } from "@/lib/selfhost"
import { CommandBlock } from "@/components/command-block"
import { ConfirmAction } from "@/components/list-toolbar"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog"

/** The workspace's own servers, for the pages shared with the admin panel. */
export function useSelfhost(workspace: Workspace | undefined): Selfhost {
  const queryClient = useQueryClient()
  const scope = scopeOf(workspace)
  const enabled = Boolean(workspace)
  return {
    manage: managesWorkspace(workspace),
    useServers: () => useApiQuery({ ...serversQuery(scope), enabled }).data,
    usePorts: () => useApiQuery(portsQuery).data,
    useJoin: (id) => useApiQuery(joinQuery(id)).data,
    useOutage: (server, servers) => useOutage(server, servers, workspace),
    createJoin: (input) => createJoin(scope, input),
    change: (server, change) => changeServer(scope, server, change),
    checkPorts: (server) => checkPorts(scope, server),
    update: (server) => updateServer(scope, server),
    refresh: () => refreshNetwork(queryClient),
  }
}

/**
 * What stops working when `server` no longer runs a role, or undefined when something else takes over: its region's other
 * servers, the workspace's other region, or Paperboat's relays.
 */
function useOutage(server: Server, servers: Server[], workspace: Workspace | undefined) {
  const pair = useApiQuery({ ...edgePairQuery(workspace?.id ?? ""), enabled: Boolean(workspace) }).data
  const pool = useApiQuery({ ...poolQuery("relay", scopeOf(workspace)), enabled: Boolean(workspace) }).data
  const others = servers.filter((other) => other.server_id !== server.server_id)
  return (role: Role): string | undefined => {
    if (!server[role].on) return undefined
    if (role === "relay") {
      if (pool?.mode !== "self-hosted-only" || others.some((other) => other.relay.on && other.relay.ready))
        return undefined
      return "This is your last relay and you use only your own. Connections that can’t go direct stop working."
    }
    const regions =
      pair?.kind === "self_hosted" ? [pair.primary, pair.fallback].filter((region) => region !== undefined) : []
    if (!regions.some((region) => region.id === server.region)) return undefined
    if (others.some((other) => other.region === server.region && other.tunnels.on && other.tunnels.ready))
      return undefined
    const backup = regions.find((region) => region.id !== server.region && region.status !== "unavailable")
    return backup
      ? `No other node in this region serves tunnels. ${backup.name} serves them alone.`
      : "No other node serves your tunnels. They go offline."
  }
}

/** The Remove section of a server's panel: what stops with it, and its name typed. */
export function RemoveServer({
  source,
  scope,
  server,
  servers,
  onRemoved,
}: {
  source: Selfhost
  scope: ReturnType<typeof scopeOf>
  server: Server
  servers: Server[]
  onRemoved: () => void
}) {
  const outage = source.useOutage(server, servers)
  const [removing, setRemoving] = useState(false)
  const lost = [outage("tunnels"), outage("relay")].filter(Boolean).join(" ")
  return (
    <>
      <div className="flex items-center justify-between gap-4">
        <p className="text-muted-foreground">Takes it out of this workspace now.</p>
        <Button variant="destructive" size="lg" onClick={() => setRemoving(true)}>
          Remove node
        </Button>
      </div>
      <ConfirmAction
        open={removing}
        onOpenChange={setRemoving}
        title={`Remove ${server.name}?`}
        description={`${lost ? `${lost} ` : ""}It leaves this account only.`}
        action="Remove node"
        pending="Removing…"
        confirmName={server.name}
        mutation={{
          mutationFn: () => removeServer(scope, server),
          onSuccess: async () => {
            await source.refresh()
            onRemoved()
          },
        }}
      />
    </>
  )
}

/** After Remove: what deletes Paperboat from the server itself, kept on screen until closed. */
export function RemovedServerDialog({ name, onClose }: { name: string; onClose: () => void }) {
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="gap-4 sm:max-w-md">
        <DialogTitle>{name} removed</DialogTitle>
        <p className="text-sm text-muted-foreground">pbh stays on the machine until someone runs this there:</p>
        <CommandBlock command="sudo pbh uninstall --remove-data" />
      </DialogContent>
    </Dialog>
  )
}
