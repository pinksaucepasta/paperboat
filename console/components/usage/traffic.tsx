"use client"

import { queryOptions } from "@tanstack/react-query"
import {
  trafficBreakdown,
  usageQuery,
  usageRead,
  usageSinceParams,
  usageSinceQuery,
  useApiQuery,
  type TrafficPart,
  type TrafficSource,
  type Usage,
  type Workspace,
} from "@/lib/api"
import { useFeature } from "@/lib/features"
import { allowanceWindow, useBilling, usageWindowStart } from "@/lib/billing"
import { formatBytes } from "@/lib/format"
import { useCount } from "@/lib/last-count"
import { loadState } from "@/lib/load-state"
import { defaultUsagePeriod, usageParams, usagePeriods, type UsagePeriod } from "@/lib/usage-period"
import { useTimeFormat } from "@/lib/use-time-format"
import { BarChart, BarChartFrame, BarPart } from "@/components/bar-chart"

/* What the Machines page's Bandwidth card and the Usage page share: the period they count, the paths' names and colours, and the chart. */

export const paths: { mode: TrafficPart; label: string; fill: string }[] = [
  { mode: "direct", label: "Direct", fill: "bg-path-direct" },
  { mode: "relay", label: "Relay", fill: "bg-path-relay" },
  { mode: "edge", label: "Edge", fill: "bg-path-edge" },
  { mode: "other", label: "Other", fill: "bg-muted-foreground/50" },
]
/** The paths to name: "Other" only when there is some. */
export const namedPaths = (byPath?: Record<TrafficPart, number>) =>
  paths.filter((path) => path.mode !== "other" || (byPath?.other ?? 0) > 0)

/** Those paths; while they load, the ones this page named the last time. */
export function useNamedPaths(byPath: Record<TrafficPart, number> | undefined) {
  const other = useCount("other-path", byPath && Number(byPath.other > 0))
  return paths.filter((path) => path.mode !== "other" || other > 0)
}

export type TrafficPeriod = UsagePeriod | "billing"

/**
 * The traffic of a period. "billing" is the window the included traffic counts, so the two agree; it is the default while
 * the workspace's billing answers. `machine` narrows it to one machine.
 */
export function useTraffic(workspace: Workspace | undefined, wanted: string, machine?: string | null) {
  const billing = useBilling(workspace)
  // A server that sells no plans has no billing period.
  const sells = useFeature("billing")
  const billingFailed = !sells || loadState(billing) === "failed"
  const periods: Record<string, string> = {
    ...(!billingFailed && {
      billing: !billing.data || allowanceWindow(billing.data).start ? "This billing period" : "This month",
    }),
    ...Object.fromEntries(Object.entries(usagePeriods).map(([key, { label }]) => [key, label])),
  }
  const period = (wanted in periods ? wanted : billingFailed ? defaultUsagePeriod : "billing") as TrafficPeriod
  const id = workspace?.id ?? ""
  const start = billing.data ? usageWindowStart(billing.data) : ""
  const usage = useApiQuery({
    ...(machine
      ? queryOptions({
          queryKey: ["usage-machine", id, machine, period === "billing" ? start : period],
          ...usageRead(() => {
            const params = period === "billing" ? usageSinceParams(id, start) : usageParams(id, period)
            params.set("machine_id", machine)
            return params
          }),
          staleTime: 60_000,
        })
      : period === "billing"
        ? usageSinceQuery(id, start)
        : usageQuery(id, period)),
    enabled: Boolean(id) && (period !== "billing" || Boolean(start)),
    // Another period keeps the drawn one until it arrives; another workspace or machine starts empty.
    placeholderData: (previous, query) =>
      query &&
      (query.queryKey as readonly string[]).includes(id) &&
      (machine
        ? (query.queryKey as readonly string[]).includes(machine)
        : (query.queryKey[0] as string) !== "usage-machine")
        ? previous
        : undefined,
  } as ReturnType<typeof usageSinceQuery>)
  // The billing period's start comes from billing: until that answers, it is what the reader waits for.
  return { period, periods, usage, waiting: period === "billing" && !billing.data ? billing : usage }
}

type Bucket = { start: string; by: Record<TrafficPart, number>; total: number }
export const bucketsOf = (usage: Usage, source: TrafficSource): Bucket[] =>
  usage.series.map((point) => {
    const { upload, download, byPath } = trafficBreakdown(point, source)
    return { start: point.start, by: byPath, total: upload + download }
  })

/** Traffic per hour or day (the server's buckets), stacked by path. */
export function TrafficChart({ buckets, className }: { buckets: Bucket[]; className: string }) {
  const time = useTimeFormat()
  if (!buckets.some((bucket) => bucket.total))
    return (
      <BarChartFrame className={className} from="No traffic in this period">
        {null}
      </BarChartFrame>
    )
  const last = buckets.length - 1
  const hourly = last > 0 && Date.parse(buckets[last].start) - Date.parse(buckets[last - 1].start) <= 3_600_000
  return (
    <BarChart
      title="Traffic over time"
      className={className}
      bars={buckets.map(({ start, by, total }) => ({
        key: start,
        label: time.date(start, hourly ? "hour" : "day"),
        value: total,
        text: formatBytes(total),
        parts: namedPaths(by).map(({ mode, label, fill }) => ({
          key: mode,
          label,
          fill,
          value: by[mode],
          text: formatBytes(by[mode]),
        })),
      }))}
    />
  )
}

export const PathName = ({ path }: { path: (typeof paths)[number] }) => <BarPart label={path.label} fill={path.fill} />
