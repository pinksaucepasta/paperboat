"use client"

import { MegaphoneIcon } from "@phosphor-icons/react"
import { AnnouncementDialog } from "@/components/announcements/announcement-dialog"
import { DataTable, Name } from "@/components/data-table"
import { copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import { useCan, type Data, type Schemas } from "@/lib/api"
import type { Scope } from "@/lib/customers"
import { useCursorList } from "@/lib/paging"

type Installation = Schemas["SelfhostInstallation"]

/** The servers a customer runs themselves for their own regions. A server that does both jobs is one row. */
export function OwnServers({ scope, id }: { scope: Scope; id: string }) {
  const admin = useCan("admin")
  const list = useCursorList<Data<"/v1/admin/selfhost/installations">>("/v1/admin/selfhost/installations", { scope_kind: scope === "team" ? "team" : "account", scope_id: id, sort: "newest" }, { cursor: "cursor" })
  return (
    <DataTable
      what="their servers"
      list={list}
      rows={(d) => [...Map.groupBy(d.installations, (i) => i.endpoint_host || i.installation_id).values()].map(([first]) => first)}
      rowKey={(i) => i.installation_id}
      empty="They run no servers of their own."
      columns={[
        { header: "Server", cell: (i) => <Name title={i.name || i.endpoint_host} below={i.name ? i.endpoint_host : undefined} wrong={i.ready ? undefined : "down"} /> },
        { header: "Region", className: "hidden w-40 md:table-cell", cell: (i) => i.region },
        {
          header: "Version",
          className: "hidden w-44 sm:table-cell",
          cell: (i) => (
            <>
              <div className="truncate tabular-nums">{i.version || "Unknown"}</div>
              {(i.update_required || i.update_available) && <div className="truncate text-xs text-destructive">{i.update_required ? "Must update" : `${i.update_available} is out`}</div>}
            </>
          ),
        },
        { header: "State", className: "w-36", cell: (i) => <State i={i} /> },
      ]}
      actions={(i) => [
        copyAction("server ID", i.installation_id),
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
                      title: `Please update your server ${i.name || i.endpoint_host}`,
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

function State({ i }: { i: Installation }) {
  if (i.enrollment_state === "pending") return "Being added"
  if (i.ready) return <span className="text-foreground">{i.draining ? "Being emptied" : "Running"}</span>
  return i.last_heartbeat_at ? <Time iso={i.last_heartbeat_at} relative /> : "Never seen"
}
