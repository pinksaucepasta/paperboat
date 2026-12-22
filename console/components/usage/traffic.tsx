"use client"

import { queryOptions } from "@tanstack/react-query"
import { useState } from "react"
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
import { allowanceWindow, billingQuery, usageWindowStart } from "@/lib/billing"
import { formatBytes } from "@/lib/format"
import { loadState } from "@/lib/load-state"
import { defaultUsagePeriod, usageParams, usagePeriods, type UsagePeriod } from "@/lib/usage-period"
import { useTimeFormat } from "@/lib/use-time-format"
import { cn } from "@/lib/utils"
import { Skeleton } from "@/components/ui/skeleton"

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

export type TrafficPeriod = UsagePeriod | "billing"

/**
 * The traffic of a period. "billing" is the window the included traffic counts, so the two agree; it is the default while
 * the workspace's billing answers. `machine` narrows it to one machine.
 */
export function useTraffic(workspace: Workspace | undefined, wanted: string, machine?: string | null) {
  const billing = useApiQuery(billingQuery(workspace))
  const billingFailed = loadState(billing) === "failed"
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
      (machine ? (query.queryKey as readonly string[]).includes(machine) : (query.queryKey[0] as string) !== "usage-machine")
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

/**
 * Traffic per hour or day (the server's buckets) as bars stacked by path; the bar's height is the bucket's total. Pointing at,
 * touching or stepping to a bar with the arrow keys reads out its exact values.
 */
export function TrafficChart({ buckets, className }: { buckets: Bucket[]; className: string }) {
  const [active, setActive] = useState<number>()
  const time = useTimeFormat()
  const last = buckets.length - 1
  const peak = Math.max(1, ...buckets.map((bucket) => bucket.total))
  const hourly = last > 0 && Date.parse(buckets[last].start) - Date.parse(buckets[last - 1].start) <= 3_600_000
  const label = (index: number) => time.date(buckets[index].start, hourly ? "hour" : "day")
  const at = active === undefined ? undefined : buckets[Math.min(active, last)]
  const point = (event: React.PointerEvent<HTMLDivElement>) => {
    const box = event.currentTarget.getBoundingClientRect()
    const index = Math.floor(((event.clientX - box.left) / box.width) * buckets.length)
    setActive(Math.max(0, Math.min(last, index)))
  }
  const step = (event: React.KeyboardEvent) => {
    const from = active ?? last
    const to = { ArrowLeft: from - 1, ArrowRight: from + 1, Home: 0, End: last }[event.key]
    if (to !== undefined) {
      event.preventDefault()
      setActive(Math.max(0, Math.min(last, to)))
    } else if (event.key === "Escape") setActive(undefined)
  }
  const readout = (index: number) =>
    [
      `${label(index)}: ${formatBytes(buckets[index].total)}`,
      ...namedPaths(buckets[index].by).map((path) => `${path.label} ${formatBytes(buckets[index].by[path.mode])}`),
    ].join(", ")
  if (last < 0) return <TrafficChartFrame className={className} />

  return (
    <TrafficChartFrame className={className} from={label(0)} to={last > 0 ? label(last) : undefined}>
      <div
        role="slider"
        aria-label="Traffic over time"
        aria-valuemin={0}
        aria-valuemax={last}
        aria-valuenow={active ?? last}
        aria-valuetext={readout(Math.min(active ?? last, last))}
        tabIndex={0}
        className="absolute inset-0 flex touch-pan-y rounded-sm outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
        onPointerMove={point}
        onPointerDown={point}
        onPointerLeave={(event) => event.pointerType === "mouse" && setActive(undefined)}
        onKeyDown={step}
        onBlur={() => setActive(undefined)}
      >
        {buckets.map((bucket) => (
          <div
            key={bucket.start}
            className={cn(
              "flex min-w-0 flex-1 items-end justify-center px-[min(1.5px,10%)] transition-opacity",
              at && bucket !== at && "opacity-40",
            )}
          >
            <div
              className="flex w-full max-w-6 flex-col-reverse gap-px overflow-hidden rounded-t-[3px]"
              style={{ height: `${(bucket.total / peak) * 100}%`, minHeight: bucket.total ? 2 : 0 }}
            >
              {paths.map(
                (path) =>
                  bucket.by[path.mode] > 0 && (
                    <span key={path.mode} className={cn("basis-0", path.fill)} style={{ flexGrow: bucket.by[path.mode] }} />
                  ),
              )}
            </div>
          </div>
        ))}
      </div>
      {at && active !== undefined && (
        // Slid by its own share of the width, so it stays inside the chart at both ends.
        <div
          className="pointer-events-none absolute bottom-full z-10 mb-1.5 flex w-36 flex-col gap-1 rounded-md bg-popover p-2.5 text-xs text-popover-foreground shadow-md ring-1 ring-foreground/10"
          style={{
            left: `${((active + 0.5) / buckets.length) * 100}%`,
            transform: `translateX(-${((active + 0.5) / buckets.length) * 100}%)`,
          }}
          data-traffic-readout
        >
          <span className="flex justify-between gap-3">
            <span className="text-muted-foreground">{label(active)}</span>
            <span className="font-medium">{formatBytes(at.total)}</span>
          </span>
          {namedPaths(at.by).map((path) => (
            <span key={path.mode} className="flex items-center justify-between gap-3">
              <PathName path={path} />
              <span>{formatBytes(at.by[path.mode])}</span>
            </span>
          ))}
        </div>
      )}
    </TrafficChartFrame>
  )
}

/** The chart's box: its baseline and the line of dates under it, which are placeholders while loading (`from` absent). */
export function TrafficChartFrame({
  className,
  from,
  to,
  children,
}: {
  className: string
  from?: React.ReactNode
  to?: React.ReactNode
  children?: React.ReactNode
}) {
  return (
    <div className="flex flex-col gap-2">
      <div className={cn("relative border-b border-foreground/10", className)}>{children}</div>
      <div className="flex h-4 items-center justify-between text-xs text-muted-foreground">
        {from ? <span>{from}</span> : <Skeleton className="h-2.5 w-9 bg-foreground/10" />}
        {from ? <span>{to}</span> : <Skeleton className="h-2.5 w-9 bg-foreground/10" />}
      </div>
    </div>
  )
}

export function PathName({ path }: { path: (typeof paths)[number] }) {
  return (
    <span className="flex items-center gap-1.5 whitespace-nowrap text-muted-foreground">
      <span className={cn("size-2 shrink-0 rounded-[2px]", path.fill)} />
      <span className="trim-cap">{path.label}</span>
    </span>
  )
}
