"use client"

import { HoverTip } from "@/components/hover-tip"
import type { Server } from "@/lib/network"
import { serverState } from "@/lib/selfhost"
import { useNow } from "@/lib/use-now"
import { ListHead, ListRow, ListTable } from "@/components/list-table"
import { StatusDot } from "@/components/status-dot"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Time } from "@/components/time"

/** What a server runs, in words. */
const runsLabel = ({ tunnels, relay }: Server) =>
  tunnels.on && relay.on ? "Tunnels and relay" : tunnels.on ? "Tunnels" : relay.on ? "Relay" : "Nothing"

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
    <ListTable>
      <colgroup>
        <col className="w-[42%] sm:w-[28%]" />
        <col className="hidden w-[16%] xl:table-column" />
        <col className="hidden w-[20%] sm:table-column" />
        <col />
        <col className="hidden w-[16%] lg:table-column" />
      </colgroup>
      <ListHead>
        <th>Node</th>
        <th className="hidden xl:table-cell">ID</th>
        <th className="hidden sm:table-cell">Runs</th>
        <th>Status</th>
        <th className="hidden lg:table-cell">Last seen</th>
      </ListHead>
      <tbody className="divide-y divide-divider border-b border-divider">
        {loading ? (
          <TableRowsSkeleton
            rows={2}
            columns={[
              { bar: "w-24", dot: true },
              { className: "hidden xl:table-cell", bar: "w-20" },
              { className: "hidden sm:table-cell", bar: "w-24" },
              { empty: true },
              { className: "hidden lg:table-cell", bar: "w-14" },
            ]}
          />
        ) : (
          servers.map((server) => {
            const state = serverState(server, now)
            return (
              <ListRow key={server.server_id} data-server={server.id}>
                <td>
                  <span className="flex min-w-0 items-center gap-2">
                    <button
                      type="button"
                      onClick={() => onOpen?.(server)}
                      className="min-w-0 truncate text-left font-medium outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
                    >
                      {server.name}
                    </button>
                    <span data-server-status={state.label}>
                      <HoverTip
                        label={state.label}
                        content={<StatusDot online={state.ok} warn={state.warn} bad={state.bad} letters="mixed" />}
                      />
                    </span>
                  </span>
                </td>
                <td className="hidden truncate font-mono text-code text-muted-foreground xl:table-cell">{server.id}</td>
                <td className="hidden truncate text-muted-foreground sm:table-cell">{runsLabel(server)}</td>
                <td>
                  {/* Words only for what the dot can't say: a step, a failure, what to do. */}
                  {!["Ready", "Turned off", "Not ready"].includes(state.label) && (
                    <span className="line-clamp-1 text-muted-foreground" title={state.label}>
                      {state.label}
                    </span>
                  )}
                </td>
                <td className="hidden truncate text-muted-foreground lg:table-cell">
                  {server.last_seen_at && <Time iso={server.last_seen_at} relative />}
                </td>
              </ListRow>
            )
          })
        )}
      </tbody>
    </ListTable>
  )
}
