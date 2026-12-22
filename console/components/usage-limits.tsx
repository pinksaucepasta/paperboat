"use client"

import {
  AndroidLogoIcon,
  AppleLogoIcon,
  ArrowDownIcon,
  ArrowUpIcon,
  CaretDownIcon,
  LinuxLogoIcon,
  WindowsLogoIcon,
  type Icon,
} from "@phosphor-icons/react"
import { useId } from "react"
import {
  usageSinceQuery,
  trafficBreakdown,
  useApiQuery,
  usageQuery,
  machineSummaryQuery,
  useWorkspace,
  type MachineSummary,
  type PathMode,
  type TrafficSource,
  type Usage,
} from "@/lib/api"
import {
  allowanceWindow,
  billingQuery,
  fairUse,
  formatSpeed,
  usageWindowStart,
  type BillingWorkspace,
} from "@/lib/billing"
import { formatBytes, formatPlatform } from "@/lib/format"
import { filterKeys, parseQuery, withFilter, type FilterKey } from "@/lib/machine-filter"
import { cn } from "@/lib/utils"
import { defaultUsagePeriod, usagePeriods, type UsagePeriod } from "@/lib/usage-period"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { useMachineQuery } from "@/components/machine-query"
import { Skeleton } from "@/components/ui/skeleton"
import { useTimeFormat } from "@/lib/use-time-format"
import { useShellState } from "@/lib/use-shell-state"
import { AllowanceBar, AllowanceHeadline, AllowanceLegend, useHostedSplit } from "@/components/usage/allowance"
import { LoadError } from "@/components/load-error"
import { loadState } from "@/lib/load-state"

const sources: Record<TrafficSource, string> = {
  all: "Combined",
  managed: "Managed",
  self_hosted: "Self-hosted",
}

export function UsageLimits() {
  const workspace = useWorkspace()
  const summary = useApiQuery({ ...machineSummaryQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  const billing = useApiQuery(billingQuery(workspace))
  const [chosen, setPeriod] = useShellState<UsagePeriod | "billing">("usage-limits.tsx:chosen")
  const [source, setSource] = useShellState<TrafficSource>("usage-limits.tsx:source", "all")
  // The bandwidth card opens on the billing period, the window the allowance card counts, so the
  // two agree; the other periods are one click away.
  // While billing loads the card already says what it will open on (most workspaces have a plan).
  const billingState = loadState(billing)
  const period = chosen ?? (billingState !== "failed" ? "billing" : defaultUsagePeriod)
  const periodStart = billing.data ? usageWindowStart(billing.data) : ""
  const fixed = useApiQuery({
    ...usageQuery(workspace?.id ?? "", period === "billing" ? defaultUsagePeriod : period),
    enabled: Boolean(workspace) && period !== "billing",
  })
  const since = useApiQuery(usageSinceQuery(workspace?.id ?? "", periodStart))
  const usage = period === "billing" ? since : fixed
  const periods: Record<string, string> = {
    ...(billingState !== "failed" && {
      billing: !billing.data || allowanceWindow(billing.data).start ? "This billing period" : "This month",
    }),
    ...Object.fromEntries(Object.entries(usagePeriods).map(([key, { label }]) => [key, label])),
  }
  // The billing period's start comes from billing: until billing answers, it is what the card waits for.
  const bandwidth = period === "billing" && !billing.data ? billing : usage

  return (
    // Machines and the included traffic first, then bandwidth across the other half.
    <section className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <Card
        label="Machines"
        what="machines"
        state={workspace ? loadState(summary) : "loading"}
        error={summary.error}
        retry={() => void summary.refetch()}
        skeleton={<MachinesSkeleton />}
      >
        {summary.data && <Machines summary={summary.data} />}
      </Card>
      <Card
        label="Hosted allowance"
        what="the allowance"
        state={workspace ? billingState : "loading"}
        error={billing.error}
        retry={() => void billing.refetch()}
        skeleton={<AllowanceSkeleton />}
      >
        {billing.data && workspace && <Allowance billing={billing.data} workspace={workspace.id} />}
      </Card>
      <Card
        label="Bandwidth"
        action={
          <span className="flex items-center gap-3">
            <Menu value={source} options={sources} onChange={setSource} />
            <Menu value={period} options={periods} onChange={setPeriod} />
          </span>
        }
        what="bandwidth"
        state={workspace ? loadState(bandwidth) : "loading"}
        error={bandwidth.error}
        retry={() => void bandwidth.refetch()}
        className="sm:col-span-2"
        skeleton={<BandwidthSkeleton />}
      >
        {usage.data && <Bandwidth usage={usage.data} source={source} />}
      </Card>
    </section>
  )
}

/** A label that is also a control: only the word reacts, no box around it. */
const textControl =
  "rounded-sm outline-none underline-offset-4 decoration-foreground/30 hover:text-foreground hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"

const platformIcons: Record<string, Icon> = { macos: AppleLogoIcon, linux: LinuxLogoIcon, windows: WindowsLogoIcon, android: AndroidLogoIcon }

/**
 * Online and offline side by side (how many of the workspace's machines can be reached right now),
 * then one quiet line of what they run on, all from the server's summary. Revoked machines are not
 * counted. Clicking one filters the table below.
 */
function Machines({ summary }: { summary: MachineSummary }) {
  const [query, setQuery] = useMachineQuery()
  const { filters } = parseQuery(query)
  // Clicking a label filters the table below to it; clicking it again clears that filter.
  const toggle = (key: FilterKey, value: string) => {
    setQuery(withFilter(query, key, filters[key] === value ? undefined : value))
    document.getElementById("machines-table")?.scrollIntoView({ behavior: "smooth", block: "nearest" })
  }
  const online = summary.by_state.online
  const offline = summary.total - online
  // The three platforms a computer runs always show, even at 0; phones once there is one.
  const platforms = Object.entries(summary.by_platform).filter(([platform, count]) => count > 0 || platform !== "android")
  return (
    <div className="flex flex-1 flex-col justify-between gap-4">
      <div className="grid grid-cols-2 gap-4">
        <Stat
          value={online}
          label="Online"
          dot="bg-success"
          active={filters.status === "online"}
          onClick={() => toggle("status", "online")}
        />
        <Stat
          value={offline}
          label="Offline"
          dot="bg-muted-foreground/40"
          muted={offline === 0}
          active={filters.status === "offline"}
          onClick={() => toggle("status", "offline")}
        />
      </div>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm text-muted-foreground" data-machine-platforms>
        {platforms.map(([platform, count]) => {
          const PlatformIcon = platformIcons[platform]
          const name = formatPlatform(platform === "macos" ? "darwin" : platform)
          const filterable = count > 0 && platform in filterKeys.os.options
          return (
            <span key={platform} className="flex items-center gap-1.5">
              <button
                type="button"
                title={filterable ? `Show ${name} machines` : name}
                aria-label={name}
                disabled={!filterable}
                aria-pressed={filters.os === platform}
                onClick={() => toggle("os", platform)}
                className={cn(
                  "flex rounded-sm outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 disabled:pointer-events-none",
                  filters.os === platform && "text-foreground",
                )}
              >
                {PlatformIcon ? (
                  <PlatformIcon weight="fill" className="size-4" />
                ) : (
                  <span className="trim-cap">{name}</span>
                )}
              </button>
              <span className={cn("trim-cap", count ? "text-foreground" : "text-muted-foreground")}>{count}</span>
            </span>
          )
        })}
      </div>
    </div>
  )
}
function Stat({
  value,
  label,
  dot,
  muted,
  active,
  onClick,
}: {
  value: number
  label: string
  dot: string
  muted?: boolean
  active: boolean
  onClick: () => void
}) {
  return (
    <div className="flex flex-col gap-1">
      <Figure>
        <span className={muted ? "text-muted-foreground" : undefined}>{value}</span>
      </Figure>
      <span className="flex items-center gap-1.5 text-sm text-muted-foreground">
        <span className={cn("size-2 shrink-0 rounded-full", dot)} />
        <button
          type="button"
          aria-pressed={active}
          title={active ? "Show all machines" : `Show ${label.toLowerCase()} machines`}
          onClick={onClick}
          className={cn(textControl, "trim-cap", active && "text-foreground underline")}
        >
          {label}
        </button>
      </span>
    </div>
  )
}

/**
 * What is left of this period's ONE allowance for traffic through Paperboat's hosted edges and relays (previews, tunnels, relayed
 * connections; files uploaded through a browser terminal; its typing and output are not counted), split by relay and edge; past it the
 * slowed state and the date the period resets. Direct and self-hosted traffic are not counted here.
 */
function Allowance({ billing, workspace }: { billing: BillingWorkspace; workspace: string }) {
  const fair = fairUse(billing)
  const time = useTimeFormat()
  const split = useHostedSplit(billing, workspace)
  if (!fair || fair.ownEdges) {
    return (
      <div className="flex flex-1 flex-col gap-3">
        <span className="flex items-baseline gap-2">
          <Figure>{fair?.ownEdges ? "Unlimited" : formatBytes(billing.usage_bytes)}</Figure>
          <span className="text-sm text-muted-foreground">{fair?.ownEdges ? "your own edges" : "used"}</span>
        </span>
        <span className="mt-auto text-xs text-muted-foreground">
          {fair?.ownEdges ? "Never counted or limited by Paperboat" : "No limit"}
        </span>
      </div>
    )
  }
  const until = fair.ends ? time.date(fair.ends, "day") : undefined
  return (
    <div className="flex flex-1 flex-col gap-3" data-fair-use-card data-throttled={fair.throttled}>
      <AllowanceHeadline fair={fair} until={until} speed={formatSpeed(fair.mbit)} />
      {/* The floor: the meter split by relay and edge, one row of facts that may wrap, the legend. */}
      <div className="mt-auto flex flex-col gap-2.5">
        <AllowanceBar fair={fair} split={split.byPath} />
        <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-0.5 text-xs text-muted-foreground">
          <span className="tabular-nums">{`${formatBytes(fair.used)} of ${formatBytes(fair.amount)}`}</span>
          {until && <span>Resets {until}</span>}
        </div>
        <AllowanceLegend split={split} />
      </div>
    </div>
  )
}

const paths: { mode: PathMode; label: string; color: string; dot: string }[] = [
  { mode: "direct", label: "Direct", color: "text-path-direct", dot: "bg-path-direct" },
  { mode: "relay", label: "Relay", color: "text-path-relay", dot: "bg-path-relay" },
  { mode: "edge", label: "Edge", color: "text-path-edge", dot: "bg-path-edge" },
  { mode: "unknown", label: "Unknown", color: "text-muted-foreground", dot: "bg-muted-foreground/50" },
]
/** What a placeholder draws: "Unknown" shows only when there is some. */
const usualPaths = paths.filter((path) => path.mode !== "unknown")

/**
 * Traffic Paperboat carried for the workspace's machines. "Combined" counts every path; the
 * other sources count relay and edge traffic through those nodes (direct traffic uses none).
 */
function Bandwidth({ usage, source }: { usage: Usage; source: TrafficSource }) {
  const breakdown = trafficBreakdown(usage.totals.by_path, source)
  const up = source === "all" ? usage.totals.upload_bytes : breakdown.upload
  const down = source === "all" ? usage.totals.download_bytes : breakdown.download
  const shown = paths.filter((path) =>
    path.mode === "unknown" ? breakdown.byPath.unknown > 0 : source === "all" || path.mode !== "direct",
  )

  return (
    <div className="flex flex-1 flex-col gap-3">
      {/* The total, and beside it two even lines: upload/download, then the paths (the chart's
          legend). Arrows and dots share one 12px slot so both lines start on the same edge. */}
      <div className="flex items-center gap-5">
        <Figure>{formatBytes(up + down)}</Figure>
        <div className="flex min-w-0 flex-col gap-1.5 text-xs text-muted-foreground">
          <span className="flex items-center gap-4">
            <Mark icon={<ArrowUpIcon className="size-3" />}>{formatBytes(up)}</Mark>
            <Mark icon={<ArrowDownIcon className="size-3" />}>{formatBytes(down)}</Mark>
          </span>
          {up + down > 0 && (
            <span className="flex flex-wrap items-center gap-x-4 gap-y-1.5">
              {shown.map((path) => (
                <Mark key={path.mode} icon={<span className={cn("size-1.5 rounded-full", path.dot)} />}>
                  {path.label} <span className="text-foreground">{formatBytes(breakdown.byPath[path.mode])}</span>
                </Mark>
              ))}
            </span>
          )}
        </div>
      </div>
      <Trend usage={usage} shown={shown} source={source} />
    </div>
  )
}

function Mark({ icon, children }: { icon: React.ReactNode; children: React.ReactNode }) {
  return (
    <span className="flex items-center gap-1.5">
      <span className="flex size-3 shrink-0 items-center justify-center">{icon}</span>
      <span className="whitespace-nowrap trim-cap">{children}</span>
    </span>
  )
}

/**
 * Traffic over the period (hourly or daily, as the server buckets it), one line per path, bled
 * to the card's edges and bottom so it reads as the card's floor.
 */
function Trend({ usage, shown, source }: { usage: Usage; shown: typeof paths; source: TrafficSource }) {
  const gradientId = useId()
  if (usage.series.length < 2) return null
  const perPoint = usage.series.map((point) => trafficBreakdown(point.by_path, source).byPath)
  const lines = shown.map((path) => ({
    key: path.mode,
    color: path.color,
    values: perPoint.map((point) => point[path.mode]),
  }))
  const peak = Math.max(1, ...lines.flatMap((line) => line.values))
  // Each area fades from its line down to nothing (eased, so it does not band); the lines stay
  // crisp, which is what keeps the chart readable.
  const fade = [
    [0, 0.2],
    [0.25, 0.14],
    [0.5, 0.07],
    [0.75, 0.02],
    [1, 0],
  ] as const
  return (
    <svg
      viewBox="0 0 100 32"
      preserveAspectRatio="none"
      className="-mx-5 mt-auto -mb-5 h-16 w-[calc(100%+2.5rem)] shrink-0"
      aria-hidden
    >
      {lines.map(({ key, color, values }) => {
        const points = values.map((value, index): [number, number] => [
          (index / (values.length - 1)) * 100,
          32 - (value / peak) * 26,
        ])
        const line = smoothPath(points)
        return (
          <g key={key} className={color}>
            <linearGradient id={`${gradientId}-${key}`} x1="0" y1="0" x2="0" y2="1">
              {fade.map(([offset, opacity]) => (
                <stop key={offset} offset={offset} stopColor="currentColor" stopOpacity={opacity} />
              ))}
            </linearGradient>
            <path d={`${line} L100,32 L0,32 Z`} fill={`url(#${gradientId}-${key})`} />
            <path d={line} className="fill-none stroke-current" strokeWidth={1.5} vectorEffect="non-scaling-stroke" />
          </g>
        )
      })}
    </svg>
  )
}

/**
 * A smooth curve through the points using monotone cubic interpolation (Fritsch–Carlson): unlike
 * plain splines it never overshoots, so traffic never dips below zero or peaks above the data.
 */
export function smoothPath(points: [number, number][]): string {
  const n = points.length
  const slopes: number[] = []
  for (let i = 0; i < n - 1; i++) {
    slopes.push((points[i + 1][1] - points[i][1]) / (points[i + 1][0] - points[i][0]))
  }
  const tangents = points.map((_, i) => {
    if (i === 0) return slopes[0]
    if (i === n - 1) return slopes[n - 2]
    return slopes[i - 1] * slopes[i] <= 0 ? 0 : (slopes[i - 1] + slopes[i]) / 2
  })
  for (let i = 0; i < n - 1; i++) {
    if (slopes[i] === 0) {
      tangents[i] = tangents[i + 1] = 0
      continue
    }
    const a = tangents[i] / slopes[i]
    const b = tangents[i + 1] / slopes[i]
    const sum = a * a + b * b
    if (sum > 9) {
      const t = 3 / Math.sqrt(sum)
      tangents[i] = t * a * slopes[i]
      tangents[i + 1] = t * b * slopes[i]
    }
  }
  let d = `M${points[0][0].toFixed(2)},${points[0][1].toFixed(2)}`
  for (let i = 0; i < n - 1; i++) {
    const [x0, y0] = points[i]
    const [x1, y1] = points[i + 1]
    const h = (x1 - x0) / 3
    d += ` C${(x0 + h).toFixed(2)},${(y0 + tangents[i] * h).toFixed(2)} ${(x1 - h).toFixed(2)},${(y1 - tangents[i + 1] * h).toFixed(2)} ${x1.toFixed(2)},${y1.toFixed(2)}`
  }
  return d
}

/** A compact "value ⌄" menu for the card header, like the period picker. */
function Menu<T extends string>({
  value,
  options,
  onChange,
}: {
  value: T
  options: Record<string, string>
  onChange: (value: T) => void
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger className="flex items-center gap-1 rounded-sm outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 data-popup-open:text-foreground">
        {options[value]}
        <CaretDownIcon className="size-3" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-44">
        <DropdownMenuRadioGroup value={value} onValueChange={(next) => onChange(next as T)}>
          {Object.entries(options).map(([key, label]) => (
            <DropdownMenuRadioItem key={key} value={key}>
              {label}
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function Card({
  label,
  action,
  what,
  state,
  error,
  retry,
  className,
  skeleton,
  children,
}: {
  label: string
  action?: React.ReactNode
  /** What failed, for the error's sentence. */
  what: string
  state: ReturnType<typeof loadState>
  error: Error | null
  retry: () => void
  className?: string
  /** The card's own layout with placeholders for its numbers, shown while loading. */
  skeleton: React.ReactNode
  children: React.ReactNode
}) {
  return (
    // One height for all three cards, loading and loaded (the tallest loaded body is 110 px; the
    // grid stretches the others to it), so nothing moves when data arrives.
    <div className={cn("surface-pattern flex min-h-[11.25rem] flex-col gap-3 p-5", className)}>
      <div className="flex items-center justify-between text-xs text-muted-foreground">
        <span className="font-medium">{label}</span>
        {action}
      </div>
      {state === "loading" ? (
        skeleton
      ) : state === "failed" ? (
        <LoadError what={what} error={error} retry={retry} className="flex-1 py-0" />
      ) : (
        children
      )}
    </div>
  )
}

/** Placeholders on the cards' patterned fill need more contrast than the page's. */
const onCard = "bg-foreground/10"
/** A number placeholder on the figure's 36 px line, and a short one on a 16 px text-xs line. */
const figureSkeleton = (width: string) => (
  <span className="flex h-9 items-center">
    <Skeleton className={cn("h-6", onCard, width)} />
  </span>
)
const smallSkeleton = (width: string) => <Skeleton className={cn("my-[3px] h-2.5", onCard, width)} />

/** The Machines card's layout (two counts with their labels, the platform row) without the numbers. */
function MachinesSkeleton() {
  return (
    <div className="flex flex-1 flex-col justify-between gap-4">
      <div className="grid grid-cols-2 gap-4">
        {[
          { label: "Online", dot: "bg-success" },
          { label: "Offline", dot: "bg-muted-foreground/40" },
        ].map(({ label, dot }) => (
          <div key={label} className="flex flex-col gap-1">
            {figureSkeleton("w-10")}
            <span className="flex items-center gap-1.5 text-sm text-muted-foreground">
              <span className={cn("size-2 shrink-0 rounded-full", dot)} />
              <span className="trim-cap">{label}</span>
            </span>
          </div>
        ))}
      </div>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm text-muted-foreground">
        {[LinuxLogoIcon, AppleLogoIcon, WindowsLogoIcon].map((PlatformIcon, index) => (
          <span key={index} className="flex items-center gap-1.5">
            <PlatformIcon weight="fill" className="size-4" />
            <Skeleton className={cn("h-2.5 w-3", onCard)} />
          </span>
        ))}
      </div>
    </div>
  )
}

/** The allowance card's layout: the figure, the meter and its two rows of facts. */
function AllowanceSkeleton() {
  return (
    <div className="flex flex-1 flex-col gap-3">
      <span className="flex items-center gap-2">
        {figureSkeleton("w-28")}
        <span className="text-sm text-muted-foreground">left</span>
      </span>
      <div className="mt-auto flex flex-col gap-2.5">
        <div className="h-1.5 rounded-full bg-muted" />
        <div className="flex items-center justify-between gap-3">
          {smallSkeleton("w-24")}
          {smallSkeleton("w-20")}
        </div>
        <div className="flex items-center gap-4 text-xs whitespace-nowrap text-muted-foreground">
          {usualPaths
            .filter((path) => path.mode !== "direct")
            .map((path) => (
              <span key={path.mode} className="flex items-center gap-1.5">
                <span className={cn("size-2 shrink-0 rounded-full", path.dot)} />
                {path.label}
                <Skeleton className={cn("h-2.5 w-10", onCard)} />
              </span>
            ))}
        </div>
      </div>
    </div>
  )
}

/** The bandwidth card's layout: the total, upload/download and the legend beside it, the chart's band. */
function BandwidthSkeleton() {
  return (
    <div className="flex flex-1 flex-col gap-3">
      <div className="flex items-center gap-5">
        {figureSkeleton("w-28")}
        <div className="flex min-w-0 flex-col gap-1.5 text-xs text-muted-foreground">
          <span className="flex items-center gap-4">
            <Mark icon={<ArrowUpIcon className="size-3" />}>
              <Skeleton className={cn("inline-block h-2.5 w-12 align-middle", onCard)} />
            </Mark>
            <Mark icon={<ArrowDownIcon className="size-3" />}>
              <Skeleton className={cn("inline-block h-2.5 w-12 align-middle", onCard)} />
            </Mark>
          </span>
          <span className="flex flex-wrap items-center gap-x-4 gap-y-1.5">
            {usualPaths.map((path) => (
              <Mark key={path.mode} icon={<span className={cn("size-1.5 rounded-full", path.dot)} />}>
                {path.label} <Skeleton className={cn("inline-block h-2.5 w-12 align-middle", onCard)} />
              </Mark>
            ))}
          </span>
        </div>
      </div>
      {/* The chart's band, empty until the series arrives (no line: an idle period draws none). */}
      <div className="-mx-5 mt-auto -mb-5 h-16 shrink-0" />
    </div>
  )
}

function Figure({ children }: { children: React.ReactNode }) {
  return (
    <span className="shrink-0 font-heading text-3xl font-semibold tracking-tight whitespace-nowrap">{children}</span>
  )
}
