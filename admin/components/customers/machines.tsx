"use client"

import { DataTable, Name } from "@/components/data-table"
import { machineHref, Owner, personName } from "@/components/links"
import { copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import type { Data, Schemas } from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import { useCursorList } from "@/lib/paging"

export type Machine = Schemas["OperatorMachine"]

/** What a machine runs on: "macOS, Apple silicon". */
export const systemOf = (m: Pick<Machine, "platform" | "architecture">) => `${formatPlatform(m.platform)}, ${m.architecture === "arm64" ? (m.platform === "darwin" ? "Apple silicon" : "ARM") : "x86"}`

/** Why its last update did not work, in words. */
export const updateProblem = (m: Machine) => (m.update_state ? `Update to ${m.update_target} ${m.update_state === "rolled_back" ? "was undone" : "failed"}` : "")

export function MachineState({ machine: m }: { machine: Machine }) {
  if (m.state === "revoked" || m.state === "deleted") return "Removed"
  if (m.ready) return <span className="text-foreground">Online</span>
  return m.last_seen_at ? <Time iso={m.last_seen_at} relative /> : "Never online"
}

/** Machines, the last seen first; `owned` leaves out whose they are, on their owner's page. */
export function MachinesList({ filters, owned, empty = "No machines." }: { filters: Record<string, string>; owned?: boolean; empty?: string }) {
  const list = useCursorList<Data<"/v1/admin/machines">>("/v1/admin/machines", filters, { refetchMs: 30_000 })
  return (
    <DataTable
      what="machines"
      list={list}
      rows={(d) => d.machines}
      rowKey={(m) => m.id}
      empty={empty}
      actions={(m) => [copyAction("machine ID", m.id)]}
      columns={[
        {
          header: "Machine",
          cell: (m) => (
            <Name href={machineHref(m.id)} title={m.alias} wrong={m.ready ? undefined : "off"} />
          ),
        },
        ...(owned ? [] : [{ header: "Owner", className: "hidden w-56 sm:table-cell", cell: (m: Machine) => (m.team_id ? <Owner person={m.owner} team={{ id: m.team_id, name: m.team_name }} /> : personName(m.owner)) }]),
        { header: "System", className: "hidden w-52 md:table-cell", cell: systemOf },
        {
          header: "Version",
          className: "hidden w-48 lg:table-cell",
          cell: (m) => (
            <>
              <span className="tabular-nums">{m.version || "Unknown"}</span>
              {(m.too_old || m.update_state) && <span className="ml-2 text-xs text-destructive">{m.update_state ? (m.update_state === "rolled_back" ? "Update undone" : "Update failed") : "Too old, must update"}</span>}
            </>
          ),
        },
        { header: "State", className: "w-36", cell: (m) => <MachineState machine={m} /> },
      ]}
    />
  )
}
