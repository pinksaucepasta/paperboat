"use client"

import type { App } from "@/lib/api"
import { cn } from "@/lib/utils"
import { useTimeFormat } from "@/lib/use-time-format"
import { Time } from "@/components/time"
import { StatusDot } from "@/components/machine-status"
import { TableRowsSkeleton } from "@/components/skeletons"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/** The Apps tab's table: phones and TVs signed in with the Paperboat app, one row each (no address, versions or actions). */
export function AppsTable({ apps, pending, rows }: { apps: App[] | undefined; pending: boolean; rows: number }) {
  return (
    <table className="w-full table-fixed text-sm">
      <colgroup>
        <col />
        <col className="w-[34%] md:w-[28%]" />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
          <th>App</th>
          <th>Last seen</th>
        </tr>
      </thead>
      <tbody className="divide-y divide-divider">
        {pending && <TableRowsSkeleton rows={rows} columns={[{ bar: "w-28", dot: true }, { bar: "w-20" }]} />}
        {apps?.map((app) => (
          <tr key={app.id} className="transition-colors hover:bg-surface [&>td]:h-14 [&>td]:px-3">
            <td>
              <div className="flex h-[1lh] min-w-0 items-center gap-2">
                <span className="block truncate-x trim-cap font-medium">{app.label}</span>
                <AppDot app={app} />
              </div>
            </td>
            <td className="text-muted-foreground">
              {app.last_seen_at ? <Time iso={app.last_seen_at} relative /> : "Never"}
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

/** The dot beside an app's name; hovering it says whether Paperboat is open on it. */
function AppDot({ app, className }: { app: App; className?: string }) {
  const time = useTimeFormat()
  const label = app.online ? "Connected" : app.last_seen_at && time.now ? `Last seen ${time.relative(app.last_seen_at)}` : "Offline"
  return (
    <Tooltip>
      <TooltipTrigger render={<span className={cn("-m-1.5 inline-flex p-1.5", className)} />} aria-label={label}>
        <StatusDot online={app.online} />
      </TooltipTrigger>
      <TooltipContent side="top">{label}</TooltipContent>
    </Tooltip>
  )
}
