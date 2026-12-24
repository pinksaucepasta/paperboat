"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { managesWorkspace, useApiQuery, type Workspace } from "@/lib/api"
import { changeServer, edgePairQuery, poolQuery, refreshNetwork, scopeOf, type Server } from "@/lib/network"
import { ErrorMessage } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { SettingRow } from "@/components/section"
import { PanelSection } from "@/components/services/panel-section"
import { Switch } from "@/components/ui/switch"

type Role = "tunnels" | "relay"

const roles: { role: Role; label: string; what: string }[] = [
  { role: "tunnels", label: "Tunnels", what: "Serves your tunnels to the internet." },
  { role: "relay", label: "Relay", what: "Carries connections between your computers that can’t go direct." },
]

/**
 * What stops working when `server` no longer runs a role, or undefined when something else takes over: its region's other
 * servers, the workspace's other region, or Paperboat's relays.
 */
export function useOutage(server: Server, servers: Server[], workspace: Workspace | undefined) {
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

/** What a server runs: a switch for tunnels and one for the relay. Turning off asks first when something goes offline. */
export function ServerRuns({
  server,
  servers,
  workspace,
}: {
  server: Server
  servers: Server[]
  workspace: Workspace | undefined
}) {
  const queryClient = useQueryClient()
  const outage = useOutage(server, servers, workspace)
  const [asking, setAsking] = useState<Role>()
  const change = useMutation({
    mutationFn: ({ role, on }: { role: Role; on: boolean }) => changeServer(scopeOf(workspace), server, { [role]: on }),
    onSuccess: () => refreshNetwork(queryClient),
  })
  const line = (role: Role, what: string) => {
    const { on, ready, until } = server[role]
    if (!on) return until ? "Moving its work to other nodes, then it stops." : `${what} Off on this node.`
    return ready ? what : `${what} Not ready yet.`
  }
  const label = roles.find(({ role }) => role === asking)?.label.toLowerCase()
  return (
    <PanelSection title="Runs">
      <div className="flex flex-col border-t border-divider">
        {roles.map(({ role, label, what }) => (
          <SettingRow key={role} label={label} htmlFor={`runs-${role}`} description={line(role, what)}>
            <Switch
              id={`runs-${role}`}
              checked={change.isPending && change.variables.role === role ? change.variables.on : server[role].on}
              disabled={change.isPending || !server.paired || !managesWorkspace(workspace)}
              onCheckedChange={(on) => (!on && outage(role) ? setAsking(role) : change.mutate({ role, on }))}
            />
          </SettingRow>
        ))}
      </div>
      {change.isError && (
        <p className="text-destructive">
          <ErrorMessage error={change.error} />
        </p>
      )}
      <ConfirmAction
        open={asking !== undefined}
        onOpenChange={(open) => !open && setAsking(undefined)}
        title={`Turn off ${label} on ${server.name}?`}
        description={asking && outage(asking)}
        action="Turn off"
        pending="Turning off…"
        mutation={{
          mutationFn: () => changeServer(scopeOf(workspace), server, { [asking!]: false }),
          onSuccess: () => refreshNetwork(queryClient),
        }}
      />
    </PanelSection>
  )
}
