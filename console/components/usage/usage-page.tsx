"use client"

import Link from "next/link"
import { useFeature } from "@/lib/features"
import { trafficBreakdown, useWorkspace, type Machine, type TrafficSource, type Usage } from "@/lib/api"
import { loadState } from "@/lib/load-state"
import { formatBytes } from "@/lib/format"
import { cn } from "@/lib/utils"
import { FilterChip } from "@/components/filters"
import { useListScope } from "@/components/list-scope"
import { useUrlFilter } from "@/components/list-toolbar"
import { useCurrentMachine } from "@/components/machine-shell"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { LoadError } from "@/components/load-error"
import { StripedPanel } from "@/components/striped-panel"
import { TableRowsSkeleton } from "@/components/skeletons"
import { SectionHeading } from "@/components/section"
import { FairUse } from "@/components/usage/fair-use"
import { BarChartFrame } from "@/components/bar-chart"
import { bucketsOf, namedPaths, PathName, paths, TrafficChart, useTraffic } from "@/components/usage/traffic"
import { useLastCount } from "@/lib/last-count"
import { useWorkspaceId } from "@/lib/workspace"
import { useShellState } from "@/lib/use-shell-state"
import { ListHead, ListTable } from "@/components/list-table"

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
    data ? Math.min(rowsOf(data, !scope, "all").length, topRows) : undefined,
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

type Row = {
  key: string
  name: string
  detail: string
  href?: string
  paths: { mode: string; upload_bytes: number; download_bytes: number }[]
  up: number
  down: number
}

/** The ranked rows: one per machine on the workspace page, one per resource on a machine's tab; with a source, only its traffic. */
function rowsOf(usage: Usage, perMachine: boolean, source: TrafficSource): Row[] {
  const rows = new Map<string, Row>()
  for (const resource of usage.resources) {
    const { upload, download } = trafficBreakdown({ ...resource, by_path: resource.paths }, source)
    if (source !== "all" && !upload && !download) continue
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
    row.paths.push(...resource.paths.filter((path) => source === "all" || path.hosting === source))
    row.up += upload
    row.down += download
    rows.set(key, row)
  }
  return [...rows.values()].sort((a, b) => b.up + b.down - (a.up + a.down))
}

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
  const rows = rowsOf(usage, perMachine, source)
  const named = namedPaths(byPath).filter((path) => source === "all" || path.mode !== "direct")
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
              <span>Sent {formatBytes(download)}</span>
              <span>Received {formatBytes(upload)}</span>
            </span>
          </div>
          <dl className="flex flex-wrap gap-x-6 gap-y-3">
            {named.map((path) => (
              <div key={path.mode} className="flex flex-col gap-1">
                <dt className="text-xs">
                  <PathName path={path} />
                </dt>
                <dd className="text-sm">
                  {formatBytes(byPath[path.mode])}
                  {total > 0 && (
                    <span className="ml-1.5 text-xs text-muted-foreground">
                      {Math.round((byPath[path.mode] / total) * 100)}%
                    </span>
                  )}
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
          <UsageTable perMachine={perMachine}>
            {shown.map((row) => (
              <tr key={row.key} className="[&>td]:h-14 [&>td]:px-3">
                <td>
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
      {!usage.coverage.native && (
        <p className="text-sm text-muted-foreground">
          Not every machine reports its direct traffic yet, so direct totals may be low.
        </p>
      )}
    </div>
  )
}

/** The ranked table's columns and header, around its rows. */
function UsageTable({ perMachine, children }: { perMachine: boolean; children: React.ReactNode }) {
  return (
    <ListTable>
      <colgroup>
        <col />
        <col className="hidden w-[24%] lg:table-column" />
        <col className="hidden w-[12%] sm:table-column" />
        <col className="hidden w-[12%] sm:table-column" />
        <col className="w-24" />
      </colgroup>
      <ListHead>
        <th>{perMachine ? "Machine" : "Resource"}</th>
        <th className="hidden lg:table-cell">Path</th>
        <th className="hidden text-right sm:table-cell">Up</th>
        <th className="hidden text-right sm:table-cell">Down</th>
        <th className="text-right">Total</th>
      </ListHead>
      <tbody className="divide-y divide-divider border-b border-divider">{children}</tbody>
    </ListTable>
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
          <span key={entry.mode} className={entry.fill} style={{ width: `${(entry.bytes / total) * 100}%` }} />
        ) : null,
      )}
    </div>
  )
}

/** The loaded page's panel and table header, with placeholders for the numbers. */
function UsageSkeleton({ perMachine, rows }: { perMachine: boolean; rows: number }) {
  return (
    <>
      <StripedPanel className="flex flex-col gap-4 p-5">
        <div className="flex flex-wrap items-end justify-between gap-x-8 gap-y-4">
          <div className="flex flex-col gap-1.5">
            <span className="text-xs font-medium text-muted-foreground">Total</span>
            <Skeleton className="my-1 h-6 w-24 bg-foreground/10" />
            <Skeleton className="my-[3px] h-3 w-28 bg-foreground/10" />
          </div>
          <dl className="flex gap-6">
            {namedPaths().map((path) => (
              <div key={path.mode} className="flex flex-col gap-1">
                <dt className="text-xs">
                  <PathName path={path} />
                </dt>
                <dd>
                  <Skeleton className="my-1 h-3 w-20 bg-foreground/10" />
                </dd>
              </div>
            ))}
          </dl>
        </div>
        <BarChartFrame className="h-40" />
      </StripedPanel>
      <div className="flex flex-col gap-3">
        <SectionHeading title={perMachine ? "By machine" : "By resource"} />
        <UsageTable perMachine={perMachine}>
          <TableRowsSkeleton
            rows={rows}
            columns={[
              { bar: "w-40" },
              { className: "hidden lg:table-cell", track: true },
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
