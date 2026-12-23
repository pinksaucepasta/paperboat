"use client"

import { ShareNetworkIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useState } from "react"
import { ApiError } from "@/lib/api"
import { formatBytes } from "@/lib/format"
import { formatDuration } from "@/lib/recordings"
import { pathText, protocolText, reasonText, type Flow, type FlowPage } from "@/lib/logs"
import { useTimeFormat } from "@/lib/use-time-format"
import { useCopy, CopyIcons } from "@/components/copy-button"
import { LogsInfo, type LogPlace } from "@/components/logs/logs-page"
import { LogDrawer, LogTable, type LogQuery } from "@/components/logs/log-table"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"

const minute = 60_000

/** Network: the connections to the workspace's machines, allowed and refused, newest first. A row opens its details. */
export function NetworkLog({ place, query }: { place: LogPlace; query: LogQuery<FlowPage> }) {
  const time = useTimeFormat(minute)
  const [open, setOpen] = useState<Flow>()
  // A plan without flow logs (server: 409 plan_required) is an upgrade, not an error.
  if (query.error instanceof ApiError && query.error.code === "plan_required") return <Upgrade />
  const flows = query.data?.pages.flatMap((page) => page.flows) ?? []
  const dropped = query.data?.pages[0]?.dropped ?? 0
  const { filters, showMachine } = place
  const filtered = Boolean(
    filters.member ||
    filters.protocol !== "all" ||
    filters.denied ||
    filters.range !== "all",
  )
  const info = (
    <LogsInfo days={query.data?.pages[0]?.retention_days} live="Connections appear within about 5 minutes." />
  )
  return (
    <>
      {dropped > 0 && (
        <p className="text-sm text-muted-foreground">
          {dropped} {dropped === 1 ? "connection was" : "connections were"} not logged.
        </p>
      )}
      <LogTable
        query={query}
        count={flows.length}
        what="connections"
        filtered={filtered}
        empty={{
          info,
          title: "No connections yet",
          description: "Terminals, commands, SSH and private access to your machines show up here.",
        }}
        columns={[
          {
            title: "Time",
            className: "w-36",
            bar: "w-24",
            info,
          },
          { title: "Source", bar: "w-32" },
          { title: "Destination", className: "hidden sm:table-cell", bar: "w-28" },
          { title: "Protocol", className: "hidden w-28 md:table-cell", bar: "w-16" },
          { title: "Path", className: "hidden w-24 lg:table-cell", bar: "w-12" },
          { title: "Bytes", className: "hidden w-44 text-right lg:table-cell", bar: "w-20" },
          { title: "Duration", className: "hidden w-24 text-right md:table-cell", bar: "w-10" },
          { title: "Result", className: "w-[22%] md:w-36", bar: "w-16" },
        ]}
      >
        {flows.map((flow) => (
          <tr key={flow.id} className="relative h-14 hover:bg-surface [&>td]:px-3" data-log-row={flow.id}>
            <td className="whitespace-nowrap text-muted-foreground tabular-nums">
              <time dateTime={flow.started_at} title={time.dateTime(flow.started_at)}>
                {time.relative(flow.started_at)}
              </time>
            </td>
            <td>
              <button
                type="button"
                className="block w-full truncate text-left after:absolute after:inset-0"
                onClick={() => setOpen(flow)}
              >
                {source(flow, place)}
              </button>
            </td>
            <td className="hidden truncate sm:table-cell">{destination(flow, showMachine)}</td>
            <td className="hidden truncate md:table-cell">{protocolText(flow.protocol)}</td>
            <td className="hidden truncate text-muted-foreground lg:table-cell">{pathText(flow.path)}</td>
            <td className="hidden text-right whitespace-nowrap text-muted-foreground tabular-nums lg:table-cell">
              {formatBytes(flow.bytes_up)} up, {formatBytes(flow.bytes_down)} down
            </td>
            <td className="hidden text-right text-muted-foreground tabular-nums md:table-cell">
              {flow.open ? "Open" : formatDuration(flow.duration_ms / 1000)}
            </td>
            <td className="truncate">
              <Result flow={flow} />
            </td>
          </tr>
        ))}
      </LogTable>
      {open && <FlowDrawer flow={open} place={place} onClose={() => setOpen(undefined)} />}
    </>
  )
}

function source(flow: Flow, place: LogPlace) {
  if (place.personal && flow.source.machine_name) return flow.source.machine_name
  const who =
    (flow.source.account_id && place.memberNames.get(flow.source.account_id)) || flow.source.email || "Unknown user"
  return flow.source.machine_name ? `${who} · ${flow.source.machine_name}` : who
}

function destination(flow: Flow, withMachine = true) {
  const target = flow.destination.target
  if (!withMachine) return target ?? ""
  return target ? `${flow.destination.machine_name} · ${target}` : flow.destination.machine_name
}

function Result({ flow }: { flow: Flow }) {
  const times = flow.count > 1 && <span className="ml-2 text-muted-foreground tabular-nums">×{flow.count}</span>
  if (flow.outcome !== "denied")
    return (
      <span className="text-muted-foreground">
        Allowed
        {times}
      </span>
    )
  return (
    <>
      <Badge variant="destructive" className="font-normal">
        Denied
      </Badge>
      <span className="ml-2 text-muted-foreground">{reasonText(flow.reason)}</span>
      {times}
    </>
  )
}

function FlowDrawer({ flow, place, onClose }: { flow: Flow; place: LogPlace; onClose: () => void }) {
  const time = useTimeFormat()
  const json = useCopy(JSON.stringify(flow, null, 2))
  const at = (iso: string) => {
    const exact = time.exact(iso)
    return `${exact.local} (${exact.utc})`
  }
  const end = Date.parse(flow.ended_at ?? flow.last_seen)
  return (
    <LogDrawer
      open
      onOpenChange={(open) => !open && onClose()}
      rowId={flow.id}
      title={`${protocolText(flow.protocol)} to ${flow.destination.machine_name}`}
      fields={[
        ["Started", at(flow.started_at)],
        ["Ended", flow.ended_at ? at(flow.ended_at) : "Still open"],
        ["Last seen", at(flow.last_seen)],
        ["Duration", formatDuration(flow.duration_ms / 1000)],
        ["Source", source(flow, place)],
        ["Destination", destination(flow)],
        ["Protocol", protocolText(flow.protocol)],
        ["Path", pathText(flow.path)],
        ["Uploaded", formatBytes(flow.bytes_up)],
        ["Downloaded", formatBytes(flow.bytes_down)],
        ["Result", flow.outcome === "denied" ? `Denied: ${reasonText(flow.reason)}` : "Allowed"],
        ["Times", flow.count > 1 ? String(flow.count) : ""],
      ]}
    >
      <Button variant="outline" onClick={json.copy}>
        <CopyIcons copied={json.copied} />
        Copy JSON
      </Button>
      {flow.access_session_id && (
        <Button
          variant="outline"
          onClick={() => {
            // The access events of this connection: its member, machine and time (events carry the session in their details).
            place.go(
              {
                ...place.filters,
                view: "activity",
                protocol: "all",
                denied: false,
                q: "",
                area: "all",
                action: "machine.access_started,machine.access_ended",
                member: flow.source.account_id || place.filters.member,
                range: "custom",
                since: new Date(Date.parse(flow.started_at) - minute).toISOString(),
                until: new Date(end + minute).toISOString(),
              },
              flow.destination.machine_id,
            )
            onClose()
          }}
        >
          Show activity
        </Button>
      )}
    </LogDrawer>
  )
}

function Upgrade() {
  return (
    <Empty className="py-16" data-logs-upgrade>
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ShareNetworkIcon />
        </EmptyMedia>
        <EmptyTitle>Connection logs are part of paid plans</EmptyTitle>
        <EmptyDescription>Upgrade to see every connection to your machines here.</EmptyDescription>
      </EmptyHeader>
      <EmptyContent>
        <Button size="lg" nativeButton={false} render={<Link href="/billing" />}>
          Upgrade
        </Button>
      </EmptyContent>
    </Empty>
  )
}
