"use client"

import Link from "next/link"
import { useFeature } from "@/lib/features"
import { useWorkspace, type Machine, type TrafficSource, type Usage } from "@/lib/api"
import { trafficBreakdown } from "@/lib/api"
import { usageRows, type UsageRow } from "@/lib/usage-rows"
import { loadState } from "@/lib/load-state"
import { formatBytes } from "@/lib/format"
import { cn } from "@/lib/utils"
import { FilterChip } from "@/components/filters"
import { useListScope } from "@/components/list-scope"
import { useUrlFilter } from "@/components/list-toolbar"
import { useCurrentMachine } from "@/components/machine-shell"
import { Button } from "@/components/button"
import { LoadError } from "@/components/load-error"
import { StripedPanel } from "@/components/striped-panel"
import { SectionHeading } from "@/components/section"
import { FairUse } from "@/components/usage/fair-use"
import { BarChartFrame } from "@/components/bar-chart"
import { bucketsOf, useNamedPaths, PathName, paths, TrafficChart, useTraffic } from "@/components/usage/traffic"
import { Table } from "@/components/data-table"
import { Way } from "@/components/way"
import { useLastCount } from "@/lib/last-count"
import { useWorkspaceId } from "@/lib/workspace"
import { useShellState } from "@/lib/use-shell-state"
import { KeptWidth } from "@/components/kept"
import { TextSkeleton } from "@/components/skeletons"

/*
 * How much traffic Paperboat carried and which way it went: directly between machines, through a
 * relay, or through an edge (tunnels). From `GET /v1/usage`; these are measurements,
 * not a bill. Top to bottom: what is left of this month's allowance (workspace-wide only), then, under one
 * period selector, the traffic by path over time and who used it (per machine; per resource on a machine's tab).
 * Layout after Vercel's Usage (allowance with its reset on top, one period for everything below, a ranked table),
 * Cloudflare's analytics (one time range over a stacked chart and its top-N table) and Fly's usage (a plain
 * figure per kind of traffic).
 */

/** The machine page's Usage tab. */
export function MachineUsage() {
  return <UsagePage machine={useCurrentMachine()} />
}

/** Whose relays and edges carried the traffic. Direct traffic uses none, so it counts only for "all". */
const sources: Record<TrafficSource, string> = { all: "Combined", managed: "Managed", self_hosted: "Self-hosted" }
/** The same on a server without billing, where "managed" is the server's own nodes. */
const ownServerSources: Record<TrafficSource, string> = {
  all: "All nodes",
  managed: "Global nodes",
  self_hosted: "Own nodes",
}

const kindLabels: Record<string, string> = {
  machine: "Machine",
  terminal_session: "Terminal",
  tunnel: "Tunnel",
  file_transfer: "Files",
  // Native consumers (server/internal/resourceusage/native.go).
  terminal: "Terminal",
  exec: "Commands",
  ssh: "SSH",
  file: "Files",
  private_tcp: "Private access",
  private_udp: "Private access",
  inspector: "Request inspector",
  config_compare: "Config sync",
}

export function UsagePage({ machine: tabMachine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const { scope } = useListScope(tabMachine)
  const [wanted, setPeriod] = useUrlFilter("period", "billing")
  const [through, setSource] = useUrlFilter("hosting", "all")
  const { period, periods, usage, waiting } = useTraffic(workspace, wanted, scope)
  const data = usage.data
  const sells = useFeature("billing")
  // Without billing there is nothing to tell apart until the workspace's own nodes carried something.
  const choice = sells || Boolean(data?.totals.by_path.some((path) => path.hosting === "self_hosted"))
  const source = (choice && through in sources ? through : "all") as TrafficSource
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(
    `usage:${workspaceId}:${scope ?? ""}:${period}`,
    data ? Math.min(usageRows(data, !scope, "all", kindLabels).length, topRows) : undefined,
  )

  return (
    <section className="flex flex-col gap-6">
      {!scope && <FairUse />}
      <div className="flex flex-col gap-3">
        <SectionHeading title="Traffic" />
        <div className="flex flex-wrap gap-2">
          <FilterChip
            filter={{
              key: "period",
              label: "Period",
              quiet: true,
              value: period,
              options: periods,
              onChange: (next) => setPeriod(next!),
              required: true,
            }}
          />
          {choice && (
            <FilterChip
              filter={{
                key: "hosting",
                label: "Relays and edges",
                quiet: true,
                value: source,
                options: sells ? sources : ownServerSources,
                onChange: (next) => setSource(next!),
                required: true,
              }}
            />
          )}
        </div>
      </div>
      {loadState(waiting) === "failed" ? (
        <LoadError what="usage" error={waiting.error} retry={() => waiting.refetch()} />
      ) : !data ? (
        <UsageSkeleton perMachine={!scope} rows={lastRows ?? 3} />
      ) : (
        <Loaded usage={data} source={source} perMachine={!scope} stale={usage.isPlaceholderData} />
      )}
    </section>
  )
}

const topRows = 10

function Loaded({
  usage,
  source,
  perMachine,
  stale,
}: {
  usage: Usage
  source: TrafficSource
  perMachine: boolean
  /** The previous period's numbers, shown until the chosen one's arrive. */
  stale: boolean
}) {
  const { upload, download, byPath } = trafficBreakdown(usage.totals, source)
  const total = upload + download
  const rows = usageRows(usage, perMachine, source, kindLabels)
  const named = useNamedPaths(byPath).filter((path) => source === "all" || path.mode !== "direct")
  // The biggest few answer "what used my bandwidth"; the long tail opens on request.
  const [all, setAll] = useShellState("usage/usage-page.tsx:all", false)
  const shown = all ? rows : rows.slice(0, topRows)
  const noun = perMachine ? "machines" : "resources"

  return (
    <div className={cn("flex flex-col gap-6 transition-opacity", stale && "opacity-60")}>
      <StripedPanel className="flex flex-col gap-4 p-5">
        <div className="flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">Total</span>
            <Figure>{formatBytes(total)}</Figure>
            <span className="flex gap-4 text-xs text-muted-foreground">
              {/* Download is what others get from the machines, so it is what they sent. */}
              <span className="flex items-center gap-1">
                <Way up label="Sent" />
                {formatBytes(download)}
              </span>
              <span className="flex items-center gap-1">
                <Way label="Received" />
                {formatBytes(upload)}
              </span>
            </span>
          </div>
          <dl className="flex flex-wrap gap-x-6 gap-y-3">
            {named.map((path) => (
              <div key={path.mode} className="flex flex-col gap-1">
                <dt className="text-xs">
                  <PathName path={path} />
                </dt>
                <dd className="text-sm">
                  <KeptWidth name={path.mode}>
                    {formatBytes(byPath[path.mode])}
                    {total > 0 && (
                      <span className="ml-1.5 text-xs text-muted-foreground">
                        {Math.round((byPath[path.mode] / total) * 100)}%
                      </span>
                    )}
                  </KeptWidth>
                </dd>
              </div>
            ))}
          </dl>
        </div>
        {total > 0 && <TrafficChart buckets={bucketsOf(usage, source)} className="h-40" />}
        {total === 0 && <p className="text-sm text-muted-foreground">No traffic in this period.</p>}
      </StripedPanel>

      {rows.length > 0 && (
        <div className="flex flex-col gap-3">
          <SectionHeading title={rows.length > topRows ? `Top ${noun}` : `By ${perMachine ? "machine" : "resource"}`} />
          <UsageTable perMachine={perMachine} rows={shown} />
          {rows.length > topRows && (
            <Button variant="secondary" className="self-start" onClick={() => setAll(!all)}>
              {all ? `Show top ${topRows}` : `Show all ${rows.length}`}
            </Button>
          )}
        </div>
      )}

      {/* Footnotes below the table, so they don't push the page down when the data lands. */}
      {!usage.coverage.native && <p className="text-sm text-muted-foreground">Direct totals are approximate.</p>}
    </div>
  )
}

/** The ranked table; without `rows`, its placeholders. */
function UsageTable({
  perMachine,
  rows,
  placeholders,
}: {
  perMachine: boolean
  rows?: UsageRow[]
  placeholders?: number
}) {
  return (
    <Table
      lastLine
      items={rows}
      rowKey={(row) => row.key}
      rowProps={() => ({ still: true })}
      placeholders={placeholders}
      columns={[
        {
          header: perMachine ? "Machine" : "Resource",
          bar: "w-40",
          cell: (row) => (
            <span className="flex min-w-0 items-baseline gap-2">
              {row.href ? (
                <Link href={row.href} className="truncate font-medium underline-offset-4 hover:underline">
                  {row.name}
                </Link>
              ) : (
                <span className="truncate font-medium">{row.name}</span>
              )}
              {row.detail && <span className="shrink-0 text-xs text-muted-foreground">{row.detail}</span>}
            </span>
          ),
        },
        {
          header: "Path",
          className: "hidden w-[24%] lg:table-cell",
          track: true,
          cell: (row) => <PathBar paths={row.paths} />,
        },
        {
          header: "Up",
          head: <Way up label="Up" />,
          className: "hidden w-[12%] text-right sm:table-cell",
          cellClassName: "tabular-nums",
          bar: "w-14",
          cell: (row) => formatBytes(row.up),
        },
        {
          header: "Down",
          head: <Way label="Down" />,
          className: "hidden w-[12%] text-right sm:table-cell",
          cellClassName: "tabular-nums",
          bar: "w-14",
          cell: (row) => formatBytes(row.down),
        },
        {
          header: "Total",
          className: "w-24 text-right",
          cellClassName: "whitespace-nowrap text-foreground tabular-nums",
          bar: "w-14",
          cell: (row) => formatBytes(row.up + row.down),
        },
      ]}
    />
  )
}

/** How one row's traffic split across direct, relay and edge, as one thin bar. */
function PathBar({ paths: entries }: { paths: UsageRow["paths"] }) {
  const sums = paths.map((path) => ({
    ...path,
    bytes: entries
      .filter((entry) => entry.mode === path.mode)
      .reduce((sum, entry) => sum + entry.upload_bytes + entry.download_bytes, 0),
  }))
  const total = sums.reduce((sum, entry) => sum + entry.bytes, 0)
  if (!total) return <span className="text-muted-foreground">—</span>
  return (
    <div
      className="flex h-1.5 w-full overflow-hidden rounded-full bg-muted"
      title={sums
        .filter((entry) => entry.bytes)
        .map((entry) => `${entry.label} ${formatBytes(entry.bytes)}`)
        .join(" · ")}
    >
      {sums.map((entry) =>
        entry.bytes ? (
          <span key={entry.mode} className={entry.fill} style={{ width: `${(entry.bytes / total) * 100}%` }} />
        ) : null,
      )}
    </div>
  )
}

/** The loaded page's panel and table header, with placeholders for the numbers. */
function UsageSkeleton({ perMachine, rows }: { perMachine: boolean; rows: number }) {
  const named = useNamedPaths(undefined)
  return (
    <>
      <StripedPanel className="flex flex-col gap-4 p-5">
        <div className="flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">Total</span>
            <TextSkeleton line="text-2xl" className="w-24 bg-foreground/10" />
            <TextSkeleton line="text-xs" className="w-28 bg-foreground/10" />
          </div>
          <dl className="flex flex-wrap gap-x-6 gap-y-3">
            {named.map((path) => (
              <div key={path.mode} className="flex flex-col gap-1">
                <dt className="text-xs">
                  <PathName path={path} />
                </dt>
                <dd className="flex h-[1lh] items-center text-sm">
                  <KeptWidth name={path.mode} className="h-3 w-20 bg-foreground/10" />
                </dd>
              </div>
            ))}
          </dl>
        </div>
        <BarChartFrame className="h-40" />
      </StripedPanel>
      <div className="flex flex-col gap-3">
        <SectionHeading title={perMachine ? "By machine" : "By resource"} />
        <UsageTable perMachine={perMachine} placeholders={rows} />
      </div>
    </>
  )
}

function Figure({ children }: { children: React.ReactNode }) {
  return <span className="font-heading text-2xl font-semibold tracking-tight tabular-nums">{children}</span>
}
