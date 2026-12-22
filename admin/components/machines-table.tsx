"use client"

import { DataTable } from "@/components/data-table"
import { machineHref, RecordLink, teamHref, userHref } from "@/components/links"
import { Time } from "@/components/time"
import { StatusBadge } from "@/components/values"
import { useOperator, type Data } from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import type { CursorList } from "@/lib/paging"

type Machines = Data<"/v1/admin/machines">

/** `owned`: the list is already one owner's, so it has no owner column. */
export function MachinesTable({ list, empty, owned }: { list: CursorList<Machines>; empty: string; owned?: boolean }) {
  const role = useOperator()?.role
  // Operations may list machines but not open accounts or teams.
  const canOpenOwner = role !== "operations"
  return (
    <DataTable
      what="machines"
      list={list}
      rows={(d) => d.machines}
      rowKey={(m) => m.id}
      rowHref={(m) => machineHref(m.id)}
      empty={empty}
      columns={[
        { header: "Machine", cell: (m) => <RecordLink href={machineHref(m.id)}>{m.alias}</RecordLink> },
        { header: "State", cell: (m) => <StatusBadge state={m.deleted_at ? "removed" : m.stale ? "stale" : m.state} /> },
        { header: "Platform", className: "hidden md:table-cell", cell: (m) => `${formatPlatform(m.platform)} · ${m.architecture}` },
        ...(owned
          ? []
          : [
              {
                header: "Owner",
                className: "hidden md:table-cell",
                cell: (m: Machines["machines"][number]) =>
                  !canOpenOwner ? <span className="font-mono text-xs">{m.team_id || m.account_id}</span> : <RecordLink mono href={m.team_id ? teamHref(m.team_id) : userHref(m.account_id)}>{m.team_id || m.account_id}</RecordLink>,
              },
            ]),
        { header: "Seen", cell: (m) => (m.last_seen_at ? <Time iso={m.last_seen_at} relative /> : "Never") },
      ]}
    />
  )
}
