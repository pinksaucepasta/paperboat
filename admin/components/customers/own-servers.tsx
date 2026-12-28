"use client"

import { MegaphoneIcon } from "@phosphor-icons/react"
import { AnnouncementDialog } from "@/components/announcements/announcement-dialog"
import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { useCan, type Data, type Schemas } from "@/lib/api"
import type { Scope } from "@/lib/customers"
import { useCursorList } from "@/lib/paging"

type Installation = Schemas["SelfhostInstallation"]

/** The servers a customer runs themselves for their own regions. A server that does both jobs is one row. */
export function OwnServers({ scope, id }: { scope: Scope; id: string }) {
  const admin = useCan("admin")
  const list = useCursorList<Data<"/v1/admin/accounts/{account_id}/servers">>(
    `/v1/admin/${scope === "team" ? "teams" : "accounts"}/${encodeURIComponent(id)}/servers`,
    { sort: "newest" },
    { cursor: "cursor", refetchMs: 30_000 },
  )
  return (
    <CursorTable
      what="their nodes"
      list={list}
      rows={(d) =>
        [...Map.groupBy(d.installations, (i) => i.endpoint_host || i.installation_id).values()].map(([first]) => first)
      }
      rowKey={(i) => i.installation_id}
      empty="They run no nodes of their own."
      columns={[
        {
          header: "Node",
          cell: (i) => (
            <Name
              title={i.name || i.endpoint_host}
              state={stateOf(i)}
              mark={
                (i.enrollment_state === "pending" || i.draining) && (
                  <span className="shrink-0 text-xs text-muted-foreground trim-cap">{stateOf(i).label}</span>
                )
              }
            />
          ),
        },
        { header: "Address", className: "hidden w-64 lg:table-cell xl:w-[26%]", cell: (i) => i.endpoint_host },
        { header: "Region", className: "hidden w-40 md:table-cell xl:w-[16%]", cell: (i) => i.region },
        {
          header: "Version",
          className: "hidden w-44 sm:table-cell xl:w-[18%]",
          cell: (i) => (
            <>
              <span className="tabular-nums">{i.version || "Unknown"}</span>
              {(i.update_required || i.update_available) && (
                <span className="ml-2 text-xs text-destructive">
                  {i.update_required ? "Must update" : `${i.update_available} is out`}
                </span>
              )}
            </>
          ),
        },
        {
          header: "Last seen",
          className: "w-36 xl:w-[15%]",
          cell: (i) => (i.ready ? "Now" : i.last_heartbeat_at ? <Time iso={i.last_heartbeat_at} relative /> : "Never"),
        },
      ]}
      actions={(i) => [
        copyAction("node ID", i.installation_id),
        ...(admin && (i.update_available || i.update_required)
          ? [
              {
                key: "ask",
                label: "Ask to update",
                icon: MegaphoneIcon,
                dialog: (c: { open: boolean; onOpenChange: (open: boolean) => void }) => (
                  <AnnouncementDialog
                    {...c}
                    start={{
                      title: `Update your node ${i.name || i.endpoint_host}`,
                      body: `It runs ${i.version || "an old version"}${i.update_available ? `, ${i.update_available} is out` : ""}. Update it from its region’s page under Network.`,
                      link_url: "/network/regions",
                      audience_kind: scope === "team" ? "team" : "user",
                      audience_value: id,
                    }}
                  />
                ),
              },
            ]
          : []),
      ]}
    />
  )
}

function stateOf(i: Installation) {
  if (i.enrollment_state === "pending") return { label: "Being added", warn: true }
  if (i.ready) return i.draining ? { label: "Being emptied", warn: true } : { label: "Running", ok: true }
  return { label: i.last_heartbeat_at ? "Not answering" : "Never seen", bad: true }
}
