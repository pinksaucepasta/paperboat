"use client"

import type { ComponentType } from "react"
import {
  AppleLogoIcon,
  CaretDownIcon,
  CaretRightIcon,
  LinuxLogoIcon,
  WindowsLogoIcon,
  type IconProps,
} from "@phosphor-icons/react"
import Link from "next/link"
import { useFeatures } from "@/lib/features"
import { ListOrEmpty } from "@/components/list-or-empty"
import {
  useApiQuery,
  machineSummaryQuery,
  trafficBreakdown,
  useWorkspace,
  type MachineSummary,
  type Usage,
} from "@/lib/api"
import { useBilling, fairUse, formatSpeed, type BillingWorkspace } from "@/lib/billing"
import { formatBytes, formatCount } from "@/lib/format"
import { filterKeys, parseQuery, withFilter, type FilterKey } from "@/lib/machine-filter"
import { cn } from "@/lib/utils"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuTrigger,
} from "@/components/dropdown-menu"
import { useMachineQuery } from "@/components/machine-query"
import { Skeleton } from "@/components/ui/skeleton"
import { useTimeFormat } from "@/lib/use-time-format"
import { useShellState } from "@/lib/use-shell-state"
import { PaperboatCard } from "@/components/paperboat-card"
import { AppKindIcon } from "@/components/app-kind-icon"
import { StripedPanel } from "@/components/striped-panel"
import { AllowanceBar, AllowanceLegend, allowanceLoading, useHostedSplit } from "@/components/usage/allowance"
import { BarChartFrame } from "@/components/bar-chart"
import { bucketsOf, PathName, TrafficChart, useNamedPaths, useTraffic } from "@/components/usage/traffic"
import { KeptWidth } from "@/components/kept"
import { LoadError } from "@/components/load-error"
import { Way } from "@/components/way"
import { loadState } from "@/lib/load-state"

/**
 * The workspace at a glance, above the machine table: which machines can be reached and what they run, what is left of the
 * included traffic and what used it, how much traffic there was and when. Dense and low, so the table starts high; the managed
 * and self-hosted split is on the Usage page.
 */
export function UsageLimits() {
  const workspace = useWorkspace()
  const summary = useApiQuery({ ...machineSummaryQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  const billing = useBilling(workspace)
  const features = useFeatures()
  const [wanted, setWanted] = useShellState("usage-limits.tsx:period", "billing")
  const { period, periods, usage, waiting } = useTraffic(workspace, wanted)
  // The plan's own count, not the card's: phones run the app and take no place. Null where the plan has no limit.
  const places = billing.data?.limits?.machines

  return (
    <section className="grid grid-cols-2 gap-3 lg:grid-cols-4">
      <Card
        label="Machines"
        action={
          places &&
          places.limit !== null && (
            <span className="whitespace-nowrap">{`${formatCount(places.used)} of ${formatCount(places.limit)} used`}</span>
          )
        }
        what="machines"
        query={summary}
        ready={Boolean(workspace)}
        skeleton={<Machines />}
      >
        {summary.data && <Machines summary={summary.data} />}
      </Card>
      {/* A server without billing has no included traffic. */}
      <ListOrEmpty name="no-billing" isEmpty={features && !features.includes("billing")} empty={<PaperboatCard />}>
        <Card
          label="Included traffic"
          href="/usage"
          what="the included traffic"
          query={billing}
          ready={Boolean(workspace)}
          // As tall as its allowance form, which loads first: without a limit there is less to show.
          className="min-h-37.5"
          skeleton={<IncludedSkeleton />}
        >
          {billing.data && workspace && <Included billing={billing.data} workspace={workspace.id} />}
        </Card>
      </ListOrEmpty>
      <Card
        label="Bandwidth"
        href={period === "billing" ? "/usage" : `/usage?period=${period}`}
        action={
          <>
            {loadState(waiting) !== "failed" && <Ways usage={usage.data} />}
            <PeriodMenu value={period} options={periods} onChange={setWanted} />
          </>
        }
        what="bandwidth"
        query={waiting}
        ready={Boolean(workspace)}
        className="col-span-2"
        skeleton={<Bandwidth />}
      >
        {usage.data && <Bandwidth usage={usage.data} stale={usage.isPlaceholderData} />}
      </Card>
    </section>
  )
}

const systems: { key: keyof typeof filterKeys.os.options; icon: ComponentType<IconProps> }[] = [
  { key: "linux", icon: LinuxLogoIcon },
  { key: "macos", icon: AppleLogoIcon },
  { key: "windows", icon: WindowsLogoIcon },
  { key: "app", icon: AppKindIcon },
]

/**
 * Online and offline side by side, then what the machines run. Every count filters the table below; again clears it. Without
 * `summary`, the same card before its numbers arrive.
 */
function Machines({ summary }: { summary?: MachineSummary }) {
  const [query, setQuery] = useMachineQuery()
  const { filters } = parseQuery(query)
  const counts: Record<string, number> = { ...summary?.by_platform }
  const online = summary?.by_state.online ?? 0
  const filter = (key: FilterKey, value: string, count: number, name: string) => ({
    type: "button" as const,
    "aria-pressed": filters[key] === value,
    disabled: !count && filters[key] !== value,
    title: filters[key] === value ? "Show all machines" : `Show ${name} machines`,
    onClick: () => {
      setQuery(withFilter(query, key, filters[key] === value ? undefined : value))
      document.getElementById("machines-table")?.scrollIntoView({ behavior: "smooth", block: "nearest" })
    },
    className: cn(
      "group/count rounded-sm text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/30 enabled:hover:text-foreground",
      filters[key] === value && "text-foreground",
    ),
  })
  const state = (value: "online" | "offline", count: number, dot: string) => (
    <button {...filter("status", value, count, value)}>
      <span className="flex flex-col gap-1">
        <span className={cn("flex h-9 items-center", summary && !count && "text-muted-foreground")}>
          {summary ? <Figure>{formatCount(count)}</Figure> : <Placeholder className="h-6 w-8" />}
        </span>
        {/* A whole height, so the dot and the word round to the same pixel. */}
        <span className="flex h-2.5 items-center gap-1.5 text-sm">
          <span className={cn("size-2 shrink-0 rounded-full", dot)} />
          <span
            className={cn(
              "underline-offset-4 trim-cap group-enabled/count:group-hover/count:underline",
              filters.status === value && "underline",
            )}
          >
            {filterKeys.status.options[value]}
          </span>
        </span>
      </span>
    </button>
  )
  return (
    <div className="flex flex-1 flex-col justify-between gap-2 text-muted-foreground">
      <div className="grid grid-cols-2 gap-2">
        {state("online", online, "bg-success")}
        {state("offline", (summary?.total ?? 0) - online, "bg-muted-foreground/40")}
      </div>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs sm:gap-x-4" data-machine-platforms>
        {systems.map(({ key, icon: SystemIcon }) => {
          const name = filterKeys.os.options[key]
          return (
            <button
              key={key}
              aria-label={`${name}: ${counts[key] ?? 0}`}
              {...filter("os", key, counts[key] ?? 0, name)}
            >
              <span className="flex min-h-[1lh] items-center gap-1">
                <SystemIcon weight="fill" className="size-4" />
                {summary ? (
                  <KeptWidth name={`os-${key}`}>
                    <span
                      className={cn(
                        "underline-offset-4 group-enabled/count:text-foreground group-enabled/count:group-hover/count:underline",
                        filters.os === key && "underline",
                      )}
                    >
                      {formatCount(counts[key] ?? 0)}
                    </span>
                  </KeptWidth>
                ) : (
                  <KeptWidth name={`os-${key}`} className="h-2.5 w-2 bg-foreground/10" />
                )}
              </span>
            </button>
          )
        })}
      </div>
    </div>
  )
}

/** "8 GB", not "8.0 GB". */
const amountOf = (bytes: number) => formatBytes(bytes).replace(/\.0(?= )/, "")

/** "1.1 of 5 GB": the unit once when both share it. */
function usedOf(used: number, amount: number) {
  const [value, unit] = amountOf(used).split(" ")
  const [total, totalUnit] = amountOf(amount).split(" ")
  return `${value}${unit === totalUnit ? "" : ` ${unit}`} of ${total} ${totalUnit}`
}

/** A figure, then what stands on the card's floor. */
function Traffic({
  figure,
  note,
  data,
  children,
}: {
  figure: React.ReactNode
  note?: React.ReactNode
  data?: object
  children: React.ReactNode
}) {
  return (
    <div className="flex flex-1 flex-col justify-between gap-2" {...data}>
      <span className="flex h-8 items-center gap-1.5 sm:gap-2">
        {figure}
        {note && <span className="truncate text-xs text-muted-foreground sm:text-sm">{note}</span>}
      </span>
      <div className="flex flex-col gap-2 text-xs text-muted-foreground">{children}</div>
    </div>
  )
}
/** Two facts on one line, or one under the other where the card is narrow. */
const facts = "flex flex-wrap items-center justify-between gap-x-3 gap-y-1 whitespace-nowrap"

/**
 * What is left of this period's included traffic (through Paperboat's own relays and edges; direct and self-hosted traffic
 * is never counted) and what used it, or the reduced speed once it is used up: nothing is cut off.
 */
function Included({ billing, workspace }: { billing: BillingWorkspace; workspace: string }) {
  const fair = fairUse(billing)
  const time = useTimeFormat()
  const split = useHostedSplit(billing, workspace)
  if (!fair || fair.ownEdges)
    return (
      <Traffic
        figure={<Figure>{fair ? "Unlimited" : formatBytes(billing.usage_bytes)}</Figure>}
        note={fair ? undefined : "used"}
      >
        {fair && <span>On your own edges</span>}
        <span>{fair ? "Never counted" : "No limit"}</span>
      </Traffic>
    )
  return (
    <Traffic
      figure={
        <KeptWidth name="left">
          <Figure>{fair.throttled ? "Slowed" : amountOf(Math.max(0, fair.amount - fair.used))}</Figure>
        </KeptWidth>
      }
      note={
        fair.throttled ? (
          <>
            <span className="max-sm:hidden">to </span>
            {formatSpeed(fair.mbit)}
          </>
        ) : (
          "left"
        )
      }
      data={{ "data-fair-use-card": true, "data-throttled": fair.throttled }}
    >
      <AllowanceBar fair={fair} split={split.byPath} />
      <span className={facts}>
        <span>{usedOf(fair.used, fair.amount)}</span>
        {fair.ends && <span>Resets {time.date(fair.ends, "day")}</span>}
      </span>
      <span className="max-sm:hidden">
        <AllowanceLegend split={split} />
      </span>
    </Traffic>
  )
}

function IncludedSkeleton() {
  return (
    <Traffic figure={<KeptWidth name="left" className="h-6 w-24 bg-foreground/10" />} note="left">
      <div className="h-1.5 rounded-full bg-foreground/10" />
      <span className={facts}>
        <Placeholder className="my-[3px] h-2.5 w-16" />
        <span className="flex items-center gap-1">
          Resets <Placeholder className="h-2.5 w-9" />
        </span>
      </span>
      <span className="max-sm:hidden">
        <AllowanceLegend split={allowanceLoading} />
      </span>
    </Traffic>
  )
}

const amount = (name: string, bytes: number | undefined) => (
  <KeptWidth name={`amount-${name}`} className="h-2.5 w-11 bg-foreground/10">
    {bytes === undefined ? undefined : <span className="text-foreground">{formatBytes(bytes)}</span>}
  </KeptWidth>
)

/** What the machines sent and received, beside the period: download is what others get from them, so it is what they sent. */
function Ways({ usage }: { usage?: Usage }) {
  const traffic = usage && trafficBreakdown(usage.totals, "all")
  return (
    <span className="mr-auto ml-3 flex gap-3 whitespace-nowrap max-xl:hidden">
      <span className="flex items-center gap-1">
        <Way up label="Sent" /> {amount("sent", traffic?.download)}
      </span>
      <span className="flex items-center gap-1">
        <Way label="Received" /> {amount("received", traffic?.upload)}
      </span>
    </span>
  )
}

/** The period's total by path, and when it flowed. Without `usage`, the same card before it arrives. */
function Bandwidth({ usage, stale }: { usage?: Usage; stale?: boolean }) {
  const traffic = usage && trafficBreakdown(usage.totals, "all")
  const named = useNamedPaths(traffic?.byPath)
  return (
    <div className={cn("flex flex-1 gap-5 transition-opacity sm:gap-8", stale && "opacity-60")}>
      <div className="flex w-36 shrink-0 flex-col justify-between gap-1.5">
        <span className="flex h-8 items-center">
          {traffic ? (
            <Figure>{formatBytes(traffic.upload + traffic.download)}</Figure>
          ) : (
            <Placeholder className="h-6 w-24" />
          )}
        </span>
        <div className="flex flex-col gap-1 text-xs whitespace-nowrap">
          {named.map((path) => (
            <span key={path.mode} className="flex h-4.5 items-center justify-between">
              <PathName path={path} /> {amount(path.mode, traffic?.byPath[path.mode])}
            </span>
          ))}
        </div>
      </div>
      <div className="flex min-w-0 flex-1 flex-col justify-end">
        {usage ? (
          <TrafficChart buckets={bucketsOf(usage, "all")} className="h-17" />
        ) : (
          <BarChartFrame className="h-17" />
        )}
      </div>
    </div>
  )
}

function Figure({ children }: { children: React.ReactNode }) {
  return (
    <span className="shrink-0 font-heading text-2xl font-semibold tracking-tight whitespace-nowrap text-foreground sm:text-3xl">
      {children}
    </span>
  )
}

/** The period, as a quiet "value ⌄" menu. */
function PeriodMenu({
  value,
  options,
  onChange,
}: {
  value: string
  options: Record<string, string>
  onChange: (value: string) => void
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger className="flex items-center gap-1 rounded-sm outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 data-popup-open:text-foreground">
        {options[value]}
        <CaretDownIcon className="size-3" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-44">
        <DropdownMenuRadioGroup value={value} onValueChange={(next) => onChange(String(next))}>
          {Object.entries(options).map(([key, label]) => (
            <DropdownMenuRadioItem key={key} value={key} closeOnClick>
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
  href,
  action,
  what,
  query,
  ready,
  className,
  skeleton,
  children,
}: {
  label: string
  /** Where the label leads: the page with the details. */
  href?: string
  action?: React.ReactNode
  /** What failed, for the error's sentence. */
  what: string
  query: { data: unknown; error: Error | null; errorUpdateCount: number; refetch: () => unknown }
  /** False until the workspace is known. */
  ready: boolean
  className?: string
  /** The card's own layout with placeholders for its numbers, shown while loading. */
  skeleton: React.ReactNode
  children: React.ReactNode
}) {
  const state = ready ? loadState(query) : "loading"
  return (
    <StripedPanel className={cn("flex min-w-0 flex-col gap-2 p-4", className)}>
      <div className="flex h-4 items-center justify-between gap-3 text-xs text-muted-foreground">
        {href ? (
          <Link
            href={href}
            className="flex items-center gap-0.5 rounded-sm font-medium outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30"
          >
            {label}
            <CaretRightIcon className="size-3" />
          </Link>
        ) : (
          <span className="font-medium">{label}</span>
        )}
        {action}
      </div>
      {state === "loading" ? (
        skeleton
      ) : state === "failed" ? (
        <LoadError what={what} error={query.error} retry={() => void query.refetch()} instead={skeleton} />
      ) : (
        children
      )}
    </StripedPanel>
  )
}

/** On the cards' fill a placeholder needs more contrast than on the page. */
const Placeholder = ({ className }: { className: string }) => <Skeleton className={cn("bg-foreground/10", className)} />
