"use client"

import { ArrowDownIcon, ArrowUpIcon } from "@phosphor-icons/react"
import { queryOptions } from "@tanstack/react-query"
import Link from "next/link"
import { useState } from "react"
import { useIsMobile } from "@/hooks/use-mobile"
import { usageRead, useApiQuery, useWorkspace, type Machine, type PathMode, type Usage } from "@/lib/api"
import { loadState } from "@/lib/load-state"
import { formatBytes } from "@/lib/format"
import { usageParams, usagePeriods, type UsagePeriod } from "@/lib/usage-period"
import { cn } from "@/lib/utils"
import { FilterChip } from "@/components/filters"
import { useListScope } from "@/components/list-toolbar"
import { useCurrentMachine } from "@/components/machine-shell"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { LoadError } from "@/components/load-error"
import { TableRowsSkeleton } from "@/components/skeletons"
import { SectionHeading } from "@/components/section"
import { FairUse } from "@/components/usage/fair-use"
import { useTimeFormat } from "@/lib/use-time-format"
import { useLastCount } from "@/lib/last-count"
import { useWorkspaceId } from "@/lib/workspace"
import { useShellState } from "@/lib/use-shell-state"

/*
 * How much traffic Paperboat carried and which way it went: directly between machines, through a
 * relay, or through an edge (tunnels and previews). From `GET /v1/usage`; these are measurements,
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

const paths: { mode: PathMode; label: string; detail: string; bar: string }[] = [
  { mode: "direct", label: "Direct", detail: "Machine to machine", bar: "bg-path-direct" },
  { mode: "relay", label: "Relay", detail: "Through a relay", bar: "bg-path-relay" },
  { mode: "edge", label: "Edge", detail: "Tunnels and previews", bar: "bg-path-edge" },
  { mode: "unknown", label: "Unknown", detail: "Path not identified", bar: "bg-muted-foreground/50" },
]

const kindLabels: Record<string, string> = {
  machine: "Machine",
  terminal_session: "Terminal",
  tunnel: "Tunnel",
  preview: "Preview",
  preview_lease: "Preview",
  file_transfer: "Files",
  // Native consumers (server/internal/resourceusage/native.go).
  terminal: "Terminal",
  exec: "Commands",
  ssh: "SSH",
  file: "Files",
  private_http: "Private access",
  private_tcp: "Private access",
  inspector: "Request inspector",
  config_compare: "Config sync",
}

const usageForQuery = (workspace: string, period: UsagePeriod, machineId: string | null) =>
  queryOptions({
    queryKey: ["usage", period, workspace, machineId ?? ""],
    ...usageRead(() => {
      const params = usageParams(workspace, period)
      if (machineId) params.set("machine_id", machineId)
      return params
    }),
    staleTime: 60_000,
  })

type Split = Record<PathMode, { up: number; down: number }>

/** Totals per path for the whole period, from the server's aggregates. */
function split(usage: Usage): Split {
  const none = () => ({ up: 0, down: 0 })
  const byPath: Split = { direct: none(), relay: none(), edge: none(), unknown: none() }
  for (const path of usage.totals.by_path) {
    byPath[path.mode].up += path.upload_bytes
    byPath[path.mode].down += path.download_bytes
  }
  return byPath
}

export function UsagePage({ machine: tabMachine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  const { scope } = useListScope(tabMachine)
  const [period, setPeriod] = useShellState<UsagePeriod>("usage/usage-page.tsx:period", "7d")
  const usage = useApiQuery({ ...usageForQuery(workspace?.id ?? "", period, scope), enabled: Boolean(workspace) })
  const data = usage.data
  // The cookie's workspace: known in the browser before the session is (the prerendered shell).
  const workspaceId = useWorkspaceId()
  const lastRows = useLastCount(
    `usage:${workspaceId}:${scope ?? ""}:${period}`,
    data ? Math.min(rowsOf(data, !scope).length, topRows) : undefined,
  )

  return (
    <section className="flex flex-col gap-6">
      {!scope && <FairUse />}
      <SectionHeading
        title="Traffic"
        action={
          <FilterChip
            filter={{
              key: "period",
              label: "Period",
              value: period,
              options: Object.fromEntries(Object.entries(usagePeriods).map(([key, { label }]) => [key, label])),
              onChange: (next) => setPeriod(next as UsagePeriod),
              required: true,
            }}
          />
        }
      />
      {loadState(usage) === "failed" ? (
        <LoadError what="usage" error={usage.error} retry={() => usage.refetch()} />
      ) : !data ? (
        <UsageSkeleton perMachine={!scope} rows={lastRows ?? 3} />
      ) : (
        <Loaded usage={data} period={period} perMachine={!scope} />
      )}
    </section>
  )
}

const topRows = 10

type Row = {
  key: string
  name: string
  detail: string
  href?: string
  paths: { mode: string; upload_bytes: number; download_bytes: number }[]
  up: number
  down: number
}

/** The ranked rows: one per machine on the workspace page, one per resource on a machine's tab. */
function rowsOf(usage: Usage, perMachine: boolean): Row[] {
  const rows = new Map<string, Row>()
  for (const resource of usage.resources) {
    const key = perMachine
      ? resource.machine_id
      : `${resource.resource_kind}:${resource.resource_id}:${resource.resource_route_id ?? ""}`
    const row = rows.get(key) ?? {
      key,
      name: perMachine
        ? resource.machine_name || resource.machine_id || "Not on a machine"
        : resource.resource_name || resource.resource_id,
      detail: perMachine ? "" : (kindLabels[resource.resource_kind] ?? "Other"),
      href:
        perMachine && resource.machine_id ? `/machines/${encodeURIComponent(resource.machine_id)}/usage` : undefined,
      paths: [],
      up: 0,
      down: 0,
    }
    row.paths.push(...resource.paths)
    row.up += resource.upload_bytes
    row.down += resource.download_bytes
    rows.set(key, row)
  }
  return [...rows.values()].sort((a, b) => b.up + b.down - (a.up + a.down))
}

function Loaded({ usage, period, perMachine }: { usage: Usage; period: UsagePeriod; perMachine: boolean }) {
  const byPath = split(usage)
  const total = usage.totals.upload_bytes + usage.totals.download_bytes
  const rows = rowsOf(usage, perMachine)
  // The biggest few answer "what used my bandwidth"; the long tail opens on request.
  const [all, setAll] = useShellState("usage/usage-page.tsx:all", false)
  const shown = all ? rows : rows.slice(0, topRows)
  const noun = perMachine ? "machines" : "resources"
  const unknown = byPath.unknown.up + byPath.unknown.down > 0

  return (
    <>
      <div className="surface-pattern flex flex-col gap-4 p-5">
        <div className="flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">Total</span>
            <Figure>{formatBytes(total)}</Figure>
            <span className="flex gap-4 text-xs text-muted-foreground">
              <span className="flex items-center gap-1">
                <ArrowUpIcon className="size-3" />
                {formatBytes(usage.totals.upload_bytes)}
              </span>
              <span className="flex items-center gap-1">
                <ArrowDownIcon className="size-3" />
                {formatBytes(usage.totals.download_bytes)}
              </span>
            </span>
          </div>
          <dl className="flex flex-wrap gap-x-6 gap-y-3">
            {paths
              .filter((path) => path.mode !== "unknown" || unknown)
              .map((path) => {
                const bytes = byPath[path.mode].up + byPath[path.mode].down
                return (
                  <div key={path.mode} className="flex flex-col gap-1">
                    <dt className="flex items-center gap-1.5 text-xs text-muted-foreground">
                      <span className={cn("size-2 rounded-full", path.bar)} />
                      {path.label}
                    </dt>
                    <dd className="text-sm tabular-nums">
                      {formatBytes(bytes)}
                      <span className="ml-1.5 text-xs text-muted-foreground">
                        {total > 0 ? `${Math.round((bytes / total) * 100)}%` : ""}
                      </span>
                    </dd>
                  </div>
                )
              })}
          </dl>
        </div>
        {total > 0 && <TrafficChart usage={usage} period={period} />}
        {total === 0 && <p className="text-sm text-muted-foreground">No traffic in this period.</p>}
      </div>

      {rows.length > 0 && (
        <div className="flex flex-col gap-3">
          <SectionHeading title={rows.length > topRows ? `Top ${noun}` : `By ${perMachine ? "machine" : "resource"}`} />
          <UsageTable perMachine={perMachine}>
            {shown.map((row) => (
              <tr key={row.key} className="[&>td]:h-14 [&>td]:px-3">
                <td>
                  <span className="flex min-w-0 flex-col">
                    {row.href ? (
                      <Link href={row.href} className="truncate font-medium underline-offset-4 hover:underline">
                        {row.name}
                      </Link>
                    ) : (
                      <span className="truncate font-medium">{row.name}</span>
                    )}
                    {row.detail && <span className="text-xs text-muted-foreground">{row.detail}</span>}
                  </span>
                </td>
                <td className="hidden lg:table-cell">
                  <PathBar paths={row.paths} />
                </td>
                <td className="hidden text-right text-muted-foreground tabular-nums sm:table-cell">
                  {formatBytes(row.up)}
                </td>
                <td className="hidden text-right text-muted-foreground tabular-nums sm:table-cell">
                  {formatBytes(row.down)}
                </td>
                <td className="text-right whitespace-nowrap tabular-nums">{formatBytes(row.up + row.down)}</td>
              </tr>
            ))}
          </UsageTable>
          {rows.length > topRows && (
            <Button variant="secondary" className="self-start" onClick={() => setAll(!all)}>
              {all ? `Show top ${topRows}` : `Show all ${rows.length}`}
            </Button>
          )}
        </div>
      )}

      {/* Footnotes below the table, so they don't push the page down when the data lands. */}
      {unknown && (
        <p className="text-sm text-muted-foreground">
          Unknown is traffic a machine sent while it could not tell which path it took.
        </p>
      )}
      {!usage.coverage.native && (
        <p className="text-sm text-muted-foreground">
          Not every machine reports its direct traffic yet, so direct totals may be low.
        </p>
      )}
    </>
  )
}

/** The ranked table's columns and header, around its rows. */
function UsageTable({ perMachine, children }: { perMachine: boolean; children: React.ReactNode }) {
  return (
    <table className="w-full table-fixed text-sm">
      <colgroup>
        <col />
        <col className="hidden w-[24%] lg:table-column" />
        <col className="hidden w-[12%] sm:table-column" />
        <col className="hidden w-[12%] sm:table-column" />
        <col className="w-24" />
      </colgroup>
      <thead className="border-b border-divider text-left text-xs text-muted-foreground">
        <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
          <th>{perMachine ? "Machine" : "Resource"}</th>
          <th className="hidden lg:table-cell">Path</th>
          <th className="hidden text-right sm:table-cell">Up</th>
          <th className="hidden text-right sm:table-cell">Down</th>
          <th className="text-right">Total</th>
        </tr>
      </thead>
      <tbody className="divide-y divide-divider border-b border-divider">{children}</tbody>
    </table>
  )
}

/** How one row's traffic split across direct, relay and edge, as one thin bar. */
function PathBar({ paths: entries }: { paths: Row["paths"] }) {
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
          <span key={entry.mode} className={entry.bar} style={{ width: `${(entry.bytes / total) * 100}%` }} />
        ) : null,
      )}
    </div>
  )
}

/** The loaded page's panel and table header, with placeholders for the numbers. */
function UsageSkeleton({ perMachine, rows }: { perMachine: boolean; rows: number }) {
  return (
    <>
      <div className="surface-pattern flex flex-col gap-4 p-5">
        <div className="flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">Total</span>
            <Skeleton className="my-1 h-6 w-24" />
            <Skeleton className="my-[3px] h-3 w-28" />
          </div>
          <dl className="flex gap-6">
            {paths
              .filter((path) => path.mode !== "unknown")
              .map((path) => (
                <div key={path.mode} className="flex flex-col gap-1">
                  <dt className="flex items-center gap-1.5 text-xs text-muted-foreground">
                    <span className={cn("size-2 rounded-full", path.bar)} />
                    {path.label}
                  </dt>
                  <dd>
                    <Skeleton className="my-1 h-3.5 w-18" />
                  </dd>
                </div>
              ))}
          </dl>
        </div>
        <div className="flex flex-col gap-2">
          <div className="flex items-center justify-between text-xs text-muted-foreground">
            <Skeleton className="h-2.5 w-10" />
            <span className="flex items-center gap-1">
              <Skeleton className="h-2.5 w-12" /> at the busiest
            </span>
          </div>
          <div className={cn(chartBox, "border-b border-foreground/10")} />
          <div className="flex items-center justify-between text-xs">
            {[0, 1, 2].map((tick) => (
              <span key={tick} className="flex items-center">
                <Skeleton className="h-2.5 w-10" />
                &nbsp;
              </span>
            ))}
          </div>
        </div>
      </div>
      <div className="flex flex-col gap-3">
        <SectionHeading title={perMachine ? "By machine" : "By resource"} />
        <UsageTable perMachine={perMachine}>
          <TableRowsSkeleton
            rows={rows}
            columns={[
              { bar: "w-40", second: perMachine ? undefined : "w-16" },
              { className: "hidden lg:table-cell", bar: "w-full" },
              { className: "hidden text-right sm:table-cell", bar: "w-14" },
              { className: "hidden text-right sm:table-cell", bar: "w-14" },
              { className: "text-right", bar: "w-14" },
            ]}
          />
        </UsageTable>
      </div>
    </>
  )
}

function Figure({ children }: { children: React.ReactNode }) {
  return <span className="font-heading text-2xl font-semibold tracking-tight tabular-nums">{children}</span>
}

type Bucket = { start: string; by: Record<PathMode, number>; total: number }

/** Hourly buckets summed into calendar days. */
function perDay(buckets: Bucket[]): Bucket[] {
  const days = new Map<string, Bucket>()
  for (const bucket of buckets) {
    const key = new Date(bucket.start).toDateString()
    const day = days.get(key) ?? { start: bucket.start, by: { direct: 0, relay: 0, edge: 0, unknown: 0 }, total: 0 }
    for (const path of paths) day.by[path.mode] += bucket.by[path.mode]
    day.total += bucket.total
    days.set(key, day)
  }
  return [...days.values()]
}

const chartBox = "grid h-40 w-full grid-rows-1 items-end"

/** Traffic per hour or day, stacked by path (the server's buckets); the busiest bucket is read out until one is hovered. */
function TrafficChart({ usage, period }: { usage: Usage; period: UsagePeriod }) {
  const [hover, setHover] = useState<number>()
  const time = useTimeFormat()
  const buckets = usage.series.map((point) => {
    const by = Object.fromEntries(paths.map((path) => [path.mode, 0])) as Record<PathMode, number>
    for (const entry of point.by_path)
      if (entry.mode in by) by[entry.mode as PathMode] += entry.upload_bytes + entry.download_bytes
    return { start: point.start, by, total: point.upload_bytes + point.download_bytes }
  })
  // Phone: a day per bar for the long periods (hourly hairlines are unreadable at 350 px). shortcut: days by the browser's time zone.
  const byDay = useIsMobile() && period !== "24h"
  const shownBuckets = byDay ? perDay(buckets) : buckets
  if (shownBuckets.length < 1) return null
  const peak = Math.max(1, ...shownBuckets.map((bucket) => bucket.total))
  const label = (iso: string) => time.date(iso, period === "24h" ? "hour" : "day")
  const shown = hover ?? shownBuckets.findIndex((bucket) => bucket.total === peak)
  const current = shownBuckets[Math.max(shown, 0)]
  const ticks = [...new Set([0, Math.floor((shownBuckets.length - 1) / 2), shownBuckets.length - 1])]

  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-baseline justify-between gap-3 text-xs text-muted-foreground">
        <span>{label(current.start)}</span>
        <span>
          <span className="text-foreground tabular-nums">{formatBytes(current.total)}</span>
          {hover === undefined && " at the busiest"}
        </span>
      </div>
      <div
        className={`${chartBox} gap-px`}
        style={{ gridTemplateColumns: `repeat(${shownBuckets.length}, minmax(0, 1fr))` }}
        onMouseLeave={() => setHover(undefined)}
        role="img"
        aria-label="Traffic over time by path"
      >
        {shownBuckets.map((bucket, index) => (
          <div
            key={bucket.start}
            className={cn("flex h-full flex-col-reverse justify-start", index !== shown && "opacity-60")}
            onMouseEnter={() => setHover(index)}
          >
            {paths.map((path) => (
              <span
                key={path.mode}
                className={cn(path.bar, "min-h-0")}
                style={{ height: `${(bucket.by[path.mode] / peak) * 100}%` }}
              />
            ))}
          </div>
        ))}
      </div>
      <div className="flex justify-between text-xs text-muted-foreground tabular-nums">
        {ticks.map((index) => (
          <span key={index}>{label(shownBuckets[index].start)}</span>
        ))}
      </div>
    </div>
  )
}
