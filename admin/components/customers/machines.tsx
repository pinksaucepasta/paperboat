"use client"

import { CursorTable } from "@/components/cursor-table"
import { Name } from "@/components/data-table"
import { machineHref, Owner, personName } from "@/components/links"
import { copyAction } from "@/components/row-menu"
import { Time } from "@/components/time"
import type { Data, Schemas } from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import { useCursorList } from "@/lib/paging"

export type Machine = Schemas["OperatorMachine"]

/** What a machine runs on: "macOS, Apple silicon". */
export const systemOf = (m: Pick<Machine, "platform" | "architecture">) =>
  `${formatPlatform(m.platform)}, ${m.architecture === "arm64" ? (m.platform === "darwin" ? "Apple silicon" : "ARM") : "x86"}`

/** Why its last update did not work, in words. */
export const updateProblem = (m: Machine) =>
  m.update_state ? `Update to ${m.update_target} ${m.update_state === "rolled_back" ? "was undone" : "failed"}` : ""

const removed = (m: Machine) => m.state === "revoked" || m.state === "deleted"
export const machineState = (m: Machine) =>
  removed(m)
    ? { label: "Removed" }
    : m.ready
      ? { label: "Online", ok: true }
      : { label: m.last_seen_at ? "Offline" : "Never online" }

export function LastSeen({ machine: m }: { machine: Machine }) {
  if (removed(m)) return "Removed"
  if (m.ready) return "Now"
  return m.last_seen_at ? <Time iso={m.last_seen_at} relative /> : "Never"
}

/** Machines, the last seen first; `owned` leaves out whose they are, on their owner's page. */
export function MachinesList({
  filters,
  owned,
  empty = "No machines.",
}: {
  /** Null while they are not known. */
  filters: Record<string, string> | null
  owned?: boolean
  empty?: string
}) {
  const list = useCursorList<Data<"/v1/admin/machines">>(filters && "/v1/admin/machines", filters ?? {}, {
    refetchMs: 30_000,
  })
  return (
    <CursorTable
      what="machines"
      list={list}
      rows={(d) => d.items}
      rowKey={(m) => m.id}
      empty={empty}
      // One person has a few machines, not a page of them.
      placeholders={owned ? 3 : undefined}
      actions={(m) => [copyAction("machine ID", m.id)]}
      columns={[
        {
          header: "Machine",
          cell: (m) => <Name href={machineHref(m.id)} title={m.alias} state={machineState(m)} />,
        },
        ...(owned
          ? []
          : [
              {
                header: "Owner",
                className: "hidden w-44 sm:table-cell xl:w-[17%]",
                cell: (m: Machine) =>
                  m.team_id ? (
                    <Owner person={m.owner} team={{ id: m.team_id, name: m.team_name }} />
                  ) : (
                    personName(m.owner)
                  ),
              },
            ]),
        { header: "System", className: "hidden w-44 md:table-cell xl:w-[18%]", cell: systemOf },
        {
          header: "Version",
          className: "hidden w-60 lg:table-cell xl:w-[26%]",
          cell: (m) => (
            <>
              <span className="tabular-nums">{m.version || "Unknown"}</span>
              {(m.too_old || m.update_state) && (
                <span className="ml-2 text-xs text-destructive">
                  {m.update_state
                    ? m.update_state === "rolled_back"
                      ? "Update undone"
                      : "Update failed"
                    : "Too old, must update"}
                </span>
              )}
            </>
          ),
        },
        { header: "Last seen", className: "w-32 xl:w-[11%]", cell: (m) => <LastSeen machine={m} /> },
      ]}
    />
  )
}
