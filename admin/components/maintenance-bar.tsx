"use client"

import Link from "next/link"
import { Time } from "@/components/time"
import { useApiQuery, useCan, type Schemas } from "@/lib/api"

type Status = Schemas["MaintenanceStatus"]

/** Only admins may read the switch, so nobody else asks for it. */
export function useMaintenance() {
  return useApiQuery<Status>(["maintenance"], useCan("admin") ? "/v1/admin/maintenance" : null, 10_000)
}

export const servers = (s: Status) => `${s.servers_on} of ${s.servers} ${s.servers === 1 ? "server" : "servers"}`

export function ByFile({ machines }: { machines: string[] }) {
  if (machines.length === 0) return null
  return (
    <span className="wrap-anywhere">
      On by a file on {machines.join(", ")}. To end it there, run{" "}
      <code className="font-mono whitespace-nowrap">paperboat-server maintenance off</code> on that machine.
    </span>
  )
}

/** On every page while any server is in maintenance. A read that fails shows nothing and breaks nothing. */
export function MaintenanceBar() {
  const s = useMaintenance().data
  if (!s || (!s.on && s.servers_on_by_file.length === 0)) return null
  return (
    <aside
      className="flex flex-wrap items-baseline gap-x-4 gap-y-1 bg-warning/15 px-4 py-2 text-sm"
      aria-label="Maintenance"
      data-maintenance-bar
    >
      <span className="font-medium">{s.on ? "Maintenance is on" : "Some servers are in maintenance"}</span>
      <span className="text-muted-foreground">
        {s.since && (
          <>
            Since <Time iso={s.since} />
            {s.by && ` by ${s.by}`}.{" "}
          </>
        )}
        {servers(s)}.
      </span>
      <Link href="/settings?tab=emergency" className="font-medium underline underline-offset-4">
        Manage
      </Link>
      <span className="basis-full text-muted-foreground empty:hidden">
        <ByFile machines={s.servers_on_by_file} />
      </span>
    </aside>
  )
}
