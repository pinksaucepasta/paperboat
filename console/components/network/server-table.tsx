"use client"

import { closedPorts, updating, type Server } from "@/lib/network"
import { useNow } from "@/lib/use-now"
import { StatusDot } from "@/components/machine-status"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"

const updateSteps: Record<string, string> = {
  requested: "waiting for the server to check in",
  downloading: "downloading",
  verifying: "verifying the signed release",
  swapping: "keeping the current version",
  checking: "installing and checking health",
}

/** What a server runs, in words. */
const runsLabel = ({ tunnels, relay }: Server) =>
  tunnels.on && relay.on ? "Tunnels and relay" : tunnels.on ? "Tunnels" : relay.on ? "Relay" : "Nothing"

/** The one status a server shows. `warn` marks one that serves but needs a look; `detail` is the reason behind it. */
export function serverState(server: Server, now: number): { ok: boolean; warn?: boolean; label: string; detail?: string } {
  if (!server.paired) return { ok: false, label: "Not finished. Run its install line again, or remove it." }
  const update = server.update
  if (update && updating(server))
    return { ok: false, warn: true, label: `Updating to ${update.target_version}: ${updateSteps[update.state] ?? update.state}` }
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
    return { ok: false, warn: true, label: server.tunnels.until ? "Moving its tunnels away" : "Moving its relayed connections away" }
  const wanted = [server.tunnels, server.relay].filter((role) => role.on)
  if (!wanted.length) return { ok: false, label: "Turned off" }
  const ready = wanted.filter((role) => role.ready)
  if (!ready.length) return { ok: false, label: "Not ready" }
  if (ready.length < wanted.length)
    return { ok: false, warn: true, label: server.tunnels.ready ? "Relay not ready" : "Tunnels not ready" }
  const closed = closedPorts(server.ports.rules).length
  if (closed) return { ok: false, warn: true, label: closed === 1 ? "1 port is closed" : `${closed} ports are closed` }
  return { ok: true, label: "Ready" }
}

/** The servers of a region. A row opens the server. */
export function ServerTable({
  servers,
  loading,
  onOpen,
}: {
  servers: Server[]
  loading?: boolean
  onOpen?: (server: Server) => void
}) {
  const now = useNow()
  return (
    <table className="w-full table-fixed text-sm">
      <colgroup>
        <col className="w-[42%] sm:w-[28%]" />
        <col className="hidden w-[20%] sm:table-column" />
        <col />
        <col className="hidden w-[16%] lg:table-column" />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
          <th>Server</th>
          <th className="hidden sm:table-cell">Runs</th>
          <th>Status</th>
          <th className="hidden lg:table-cell">Last seen</th>
        </tr>
      </thead>
      <tbody className="divide-y divide-divider border-b border-divider">
        {loading ? (
          <TableRowsSkeleton
            rows={2}
            columns={[
              { bar: "w-24", second: "w-12" },
              { className: "hidden sm:table-cell", bar: "w-24" },
              { bar: "w-16", dot: true },
              { className: "hidden lg:table-cell", bar: "w-14" },
            ]}
          />
        ) : (
          servers.map((server) => {
            const state = serverState(server, now)
            return (
              <tr
                key={server.server_id}
                data-server={server.id}
                className="relative transition-colors hover:bg-surface [&>td]:h-14 [&>td]:px-3"
              >
                <td>
                  <button
                    type="button"
                    onClick={() => onOpen?.(server)}
                    className="flex w-full min-w-0 flex-col text-left outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
                  >
                    <span className="w-full truncate font-medium">{server.name}</span>
                    <span className="w-full truncate font-mono text-xs text-muted-foreground">{server.id}</span>
                  </button>
                </td>
                <td className="hidden truncate text-muted-foreground sm:table-cell">{runsLabel(server)}</td>
                <td>
                  <span className="flex items-center gap-2 text-muted-foreground">
                    <StatusDot online={state.ok} warn={state.warn} />
                    <span className="line-clamp-2" data-server-status>
                      {state.label}
                    </span>
                  </span>
                </td>
                <td className="hidden truncate text-muted-foreground lg:table-cell">
                  {server.last_seen_at && <Time iso={server.last_seen_at} relative />}
                </td>
              </tr>
            )
          })
        )}
      </tbody>
    </table>
  )
}
