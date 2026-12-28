"use client"

import { HoverTip } from "@/components/hover-tip"
import type { Server } from "@/lib/network"
import { serverState } from "@/lib/selfhost"
import { useNow } from "@/lib/use-now"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { Table } from "@/components/data-table"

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
    <Table
      lastLine
      items={loading ? undefined : servers}
      rowKey={(server) => server.server_id}
      rowProps={(server) => ({ "data-server": server.id })}
      placeholders={2}
      columns={[
        {
          header: "Node",
          className: "w-[42%] sm:w-[28%]",
          bar: "w-24",
          dot: true,
          cell: (server) => {
            const state = serverState(server, now)
            return (
              <WithDot
                capitals
                dot={
                  <span data-server-status={state.label}>
                    <HoverTip
                      label={state.label}
                      content={<StatusDot online={state.ok} warn={state.warn} bad={state.bad} />}
                    />
                  </span>
                }
              >
                <button
                  type="button"
                  onClick={() => onOpen?.(server)}
                  className="min-w-0 truncate text-left font-medium outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
                >
                  {server.name}
                </button>
              </WithDot>
            )
          },
        },
        {
          header: "ID",
          className: "hidden w-[16%] xl:table-cell",
          bar: "w-20",
          cell: (server) => <span className="block truncate font-mono text-code">{server.id}</span>,
        },
        { header: "Runs", className: "hidden w-[20%] sm:table-cell", bar: "w-24", cell: runsLabel },
        {
          header: "Status",
          empty: true,
          cell: (server) => {
            const { label } = serverState(server, now)
            // Words only for what the dot can't say: a step, a failure, what to do.
            return (
              !["Ready", "Turned off", "Not ready"].includes(label) && (
                <span className="block truncate" title={label}>
                  {label}
                </span>
              )
            )
          },
        },
        {
          header: "Last seen",
          className: "hidden w-[16%] lg:table-cell",
          bar: "w-14",
          cell: (server) => server.last_seen_at && <Time iso={server.last_seen_at} relative />,
        },
      ]}
    />
  )
}
