"use client"

import { ShareNetworkIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useState } from "react"
import { ApiError } from "@/lib/api"
import { formatBytes } from "@/lib/format"
import { formatDuration } from "@/lib/recordings"
import { flowTitle, pathText, protocolText, reasonText, type Flow, type FlowPage } from "@/lib/logs"
import { useTimeFormat } from "@/lib/use-time-format"
import { Time } from "@/components/time"
import { LogsInfo, type LogPlace } from "@/components/logs/logs-page"
import { LogDrawer, LogTable, type LogQuery } from "@/components/logs/log-table"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/button"
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Way } from "@/components/way"

const minute = 60_000

/** Network: the connections to the workspace's machines, allowed and refused, newest first. A row opens its details. */
export function NetworkLog({
  place,
  query,
  onReadingChange,
}: {
  place: LogPlace
  query: LogQuery<FlowPage>
  onReadingChange?: (reading: boolean) => void
}) {
  const time = useTimeFormat(minute)
  const [open, setOpen] = useState<Flow>()
  const openFlow = (flow: Flow | undefined) => {
    setOpen(flow)
    onReadingChange?.(Boolean(flow))
  }
  // A plan without flow logs (server: 409 plan_required) is an upgrade, not an error.
  if (query.error instanceof ApiError && query.error.code === "plan_required") return <Upgrade />
  const flows = query.data?.pages.flatMap((page) => page.flows) ?? []
  const dropped = query.data?.pages[0]?.dropped ?? 0
  const { filters, showMachine } = place
  const filtered = Boolean(filters.member || filters.protocol !== "all" || filters.denied || filters.range !== "all")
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
        items={flows}
        what="connections"
        filtered={filtered}
        empty={{
          info,
          title: "No connections yet",
          description: "Terminals, commands, SSH and private access to your machines show up here.",
        }}
        columns={[
          {
            header: "Time",
            className: "w-32 xl:w-[12%]",
            cellClassName: "whitespace-nowrap text-muted-foreground tabular-nums",
            bar: "w-24",
            info,
            cell: (flow) => (
              <time dateTime={flow.started_at} title={time.dateTime(flow.started_at)}>
                {time.relative(flow.started_at)}
              </time>
            ),
          },
          {
            header: "Source",
            cellClassName: "text-foreground",
            bar: "w-32",
            cell: (flow) => (
              <button
                type="button"
                className="block w-full truncate text-left after:absolute after:inset-0"
                onClick={() => openFlow(flow)}
              >
                {source(flow, place)}
              </button>
            ),
          },
          {
            header: "Destination",
            className: "hidden sm:table-cell",
            cellClassName: "text-foreground",
            bar: "w-28",
            cell: (flow) => destination(flow, showMachine),
          },
          {
            header: "Protocol",
            className: "hidden w-24 md:table-cell xl:w-[10%]",
            cellClassName: "text-foreground",
            bar: "w-16",
            cell: (flow) => protocolText(flow.protocol),
          },
          {
            header: "Path",
            className: "hidden w-36 lg:table-cell xl:w-[15%]",
            bar: "w-12",
            cell: (flow) => pathText(flow.path),
          },
          {
            header: "Bytes",
            className: "hidden w-40 text-right lg:table-cell xl:w-[15%]",
            cellClassName: "whitespace-nowrap tabular-nums",
            bar: "w-20",
            cell: (flow) => bytes(flow),
          },
          {
            header: "Duration",
            className: "hidden w-20 text-right 2xl:table-cell",
            cellClassName: "tabular-nums",
            bar: "w-10",
            cell: (flow) => (flow.open ? "Open" : duration(flow)),
          },
          {
            header: "Result",
            className: "w-[32%] md:w-32 xl:w-[14%]",
            cellClassName: "text-foreground",
            bar: "w-16",
            cell: (flow) => <Result flow={flow} />,
          },
        ]}
      />
      {open && <FlowDrawer flow={open} place={place} onClose={() => openFlow(undefined)} />}
    </>
  )
}

const bytes = (flow: Flow) => (
  <span className="inline-flex gap-3">
    {[true, false].map((up) => (
      <span key={String(up)} className="inline-flex items-center gap-1">
        <Way up={up} label={up ? "Up" : "Down"} />
        {formatBytes(up ? flow.bytes_up : flow.bytes_down)}
      </span>
    ))}
  </span>
)

function source(flow: Flow, place: LogPlace) {
  // Your own workspace names your computers alone; anyone else (a guest, who has no account) is named too.
  if (place.personal && flow.source.machine_name && place.memberNames.has(flow.source.account_id ?? ""))
    return flow.source.machine_name
  const who =
    (flow.source.account_id && place.memberNames.get(flow.source.account_id)) || flow.source.email || "Unknown user"
  return flow.source.machine_name ? `${who} · ${flow.source.machine_name}` : who
}

function destination(flow: Flow, withMachine = true) {
  const target = flow.destination.target
  if (!withMachine) return target ?? ""
  return target ? `${flow.destination.machine_name} · ${target}` : flow.destination.machine_name
}

/** A row that counts several connections spans them, which is no duration. */
const duration = (flow: Flow) => (flow.count > 1 ? "" : formatDuration(flow.duration_ms / 1000))

function Result({ flow }: { flow: Flow }) {
  const times = flow.count > 1 && (
    <span className="ml-2 text-muted-foreground tabular-nums max-sm:hidden">×{flow.count}</span>
  )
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
      {times}
      <span className="ml-2 text-muted-foreground max-sm:hidden" title={reasonText(flow.reason)}>
        {reasonText(flow.reason)}
      </span>
    </>
  )
}

function FlowDrawer({ flow, place, onClose }: { flow: Flow; place: LogPlace; onClose: () => void }) {
  const at = (iso: string) => <Time iso={iso} second />
  const end = Date.parse(flow.ended_at ?? flow.last_seen)
  return (
    <LogDrawer
      open
      onOpenChange={(open) => !open && onClose()}
      rowId={flow.id}
      title={flowTitle(flow)}
      json={flow}
      fields={[
        ...(flow.count > 1
          ? ([
              ["First", at(flow.started_at)],
              ["Last", at(flow.last_seen)],
            ] satisfies [string, React.ReactNode][])
          : ([
              ["Started", at(flow.started_at)],
              ["Ended", flow.ended_at ? at(flow.ended_at) : "Still open"],
              ["Last seen", at(flow.last_seen)],
              ["Duration", duration(flow)],
            ] satisfies [string, React.ReactNode][])),
        ["Source", source(flow, place)],
        ["Destination", destination(flow)],
        ["Protocol", protocolText(flow.protocol)],
        ["Path", pathText(flow.path)],
        ["Bytes", bytes(flow)],
        ["Result", flow.outcome === "denied" ? `Denied: ${reasonText(flow.reason)}` : "Allowed"],
        ["Times", flow.count > 1 ? String(flow.count) : ""],
      ]}
    >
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
