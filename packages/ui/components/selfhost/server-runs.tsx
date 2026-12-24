"use client"

import { useMutation } from "@tanstack/react-query"
import { useState } from "react"
import type { Role, Selfhost, Server } from "@/lib/selfhost"
import { ErrorMessage } from "@/components/error-reference"
import { ConfirmAction } from "@/components/list-toolbar"
import { PanelSection } from "@/components/panel-section"
import { SettingRow } from "@/components/section"
import { Switch } from "@/components/ui/switch"

const roles: { role: Role; label: string; what: string }[] = [
  { role: "tunnels", label: "Tunnels", what: "Serves your tunnels to the internet." },
  { role: "relay", label: "Relay", what: "Carries connections between your computers that can’t go direct." },
]

/** What a server runs: a switch for tunnels and one for the relay. Turning off asks first when something goes offline. */
export function ServerRuns({ source, server, servers }: { source: Selfhost; server: Server; servers: Server[] }) {
  const outage = source.useOutage(server, servers)
  const [asking, setAsking] = useState<Role>()
  const change = useMutation({
    mutationFn: ({ role, on }: { role: Role; on: boolean }) => source.change(server, { [role]: on }),
    onSuccess: source.refresh,
  })
  const line = (role: Role, what: string) => {
    const { on, ready, until } = server[role]
    if (!on) return until ? `Moving its work to other ${source.noun}s, then it stops.` : `${what} Off on this ${source.noun}.`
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
              disabled={change.isPending || !server.paired || !source.manage}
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
          mutationFn: () => source.change(server, { [asking!]: false }),
          onSuccess: source.refresh,
        }}
      />
    </PanelSection>
  )
}
