"use client"

import { LaptopIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useRouter } from "next/navigation"
import { useDeferredValue, useEffect, useState } from "react"
import { useMachines } from "@/lib/api"
import { formatPlatform } from "@/lib/format"
import { useLastCount } from "@/lib/last-count"
import { reachLabel } from "@/lib/machine-reach"
import { useTimeFormat } from "@/lib/use-time-format"
import { cn } from "@/lib/utils"
import { useWorkspaceId } from "@/lib/workspace"
import { AddMachineDialog } from "@/components/add-machine-dialog"
import { ListToolbar } from "@/components/list-toolbar"
import { LoadError } from "@/components/load-error"
import { StatusDot } from "@/components/machine-status"
import { RememberedEmpty } from "@/components/remembered-empty"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"

/**
 * For pages that show one machine at a time (Files): the workspace's machines to pick from,
 * online first, in the machines table's row pattern (name, then status dot; offline ones say since
 * when under the name). Each row opens `href(id)`, the same URL the header's machine picker sets; offline
 * machines are listed too (the page says what it can't reach). Arrow keys move between rows and
 * Enter opens one. A workspace with one machine goes straight to it. `action` sits at the right of the search field.
 */
export function MachineChooser({ href, action }: { href: (id: string) => string; action?: React.ReactNode }) {
  const router = useRouter()
  const machines = useMachines(true)
  const { date } = useTimeFormat()
  const [search, setSearch] = useState("")
  const q = useDeferredValue(search.trim().toLowerCase())
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(`machine-chooser:${workspaceId}`, machines.data?.length)
  // Whether there was no machine last time: then the page loads as its empty state, not as a table.
  const lastEmpty = useLastCount(
    `machine-chooser-empty:${workspaceId}:`,
    machines.data && Number(!machines.data.length),
  )
  const only = machines.data?.length === 1 ? machines.data[0].id : undefined
  useEffect(() => {
    if (only) router.replace(href(only))
  }, [only, href, router])

  const shown = (machines.data ?? [])
    .filter((machine) => !q || machine.alias.toLowerCase().includes(q))
    .sort((a, b) => Number(b.online) - Number(a.online) || a.alias.localeCompare(b.alias))

  // Up and down move focus between the rows' links; Enter follows the focused one.
  const move = (event: React.KeyboardEvent) => {
    if (event.key !== "ArrowDown" && event.key !== "ArrowUp") return
    const links = [...event.currentTarget.querySelectorAll<HTMLAnchorElement>("a[data-machine]")]
    if (!links.length) return
    event.preventDefault()
    const at = links.indexOf(document.activeElement as HTMLAnchorElement)
    const next = event.key === "ArrowDown" ? Math.min(at + 1, links.length - 1) : Math.max(at - 1, 0)
    links[at === -1 ? 0 : next].focus()
  }

  const empty = (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <LaptopIcon />
        </EmptyMedia>
        <EmptyTitle>No machines yet</EmptyTitle>
      </EmptyHeader>
      <EmptyContent>
        <AddMachineDialog />
      </EmptyContent>
    </Empty>
  )
  if (machines.data ? !machines.data.length : machines.isPending && lastEmpty === 1) return empty

  const list = (
    <section className="flex flex-col gap-3" onKeyDown={move}>
      <ListToolbar search={{ value: search, onChange: setSearch, placeholder: "Search machines" }}>
        {action}
      </ListToolbar>
      {!(machines.isError && !machines.data) && (
        <table className="w-full table-fixed text-sm">
          <colgroup>
            <col />
            <col className="hidden w-[30%] sm:table-column" />
          </colgroup>
          <thead className="border-b border-divider text-left text-xs text-muted-foreground">
            <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
              <th>Machine</th>
              <th className="hidden sm:table-cell">System</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-divider border-b border-divider">
            {machines.isPending ? (
              <TableRowsSkeleton
                rows={lastRows ?? 6}
                list="machine-chooser:{workspace}"
                columns={[
                  { bar: "w-36", dot: true },
                  { className: "hidden sm:table-cell", bar: "w-24" },
                ]}
              />
            ) : (
              shown.map((machine) => (
                <tr
                  key={machine.id}
                  className="group relative transition-colors focus-within:bg-surface hover:bg-surface [&>td]:h-14 [&>td]:px-3"
                >
                  <td>
                    <div className="flex h-[1lh] min-w-0 items-center gap-2">
                      <Link
                        href={href(machine.id)}
                        data-machine
                        className={cn(
                          "min-w-0 font-medium outline-none after:absolute after:inset-0",
                          !machine.online && "text-muted-foreground",
                        )}
                      >
                        <span className="block truncate-x trim-cap">{machine.alias}</span>
                      </Link>
                      <StatusDot online={machine.online} letters="small" />
                    </div>
                    {!machine.online && (
                      <div className="truncate text-xs text-muted-foreground">
                        {machine.last_seen_at ? `Offline · since ${date(machine.last_seen_at, "day")}` : "Offline"}
                      </div>
                    )}
                  </td>
                  <td className="hidden truncate text-muted-foreground sm:table-cell">
                    {machine.reach
                      ? reachLabel(machine.reach)
                      : `${formatPlatform(machine.platform)} · ${machine.architecture}`}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      )}
      {machines.isError && <LoadError what="machines" error={machines.error} retry={() => machines.refetch()} />}
      {machines.isSuccess && shown.length === 0 && (
        <p className="py-12 text-center text-sm text-muted-foreground">No machines match “{search.trim()}”</p>
      )}
    </section>
  )
  return machines.isPending && lastEmpty === undefined ? (
    <RememberedEmpty name="machine-chooser-empty" empty={empty}>
      {list}
    </RememberedEmpty>
  ) : (
    list
  )
}
