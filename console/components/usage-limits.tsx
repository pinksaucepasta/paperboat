"use client"

import { CaretDownIcon, CaretRightIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { useApiQuery, machineSummaryQuery, trafficBreakdown, useWorkspace, type MachineSummary, type Usage } from "@/lib/api"
import { billingQuery, fairUse, formatCount, formatSpeed, type BillingWorkspace } from "@/lib/billing"
import { formatBytes } from "@/lib/format"
import { parseQuery, withFilter } from "@/lib/machine-filter"
import { cn } from "@/lib/utils"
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
import { AllowanceBar } from "@/components/usage/allowance"
import { bucketsOf, namedPaths, PathName, TrafficChart, TrafficChartFrame, useTraffic } from "@/components/usage/traffic"
import { LoadError } from "@/components/load-error"
import { loadState } from "@/lib/load-state"

/**
 * One question per card: how many machines can I reach, how much included traffic is left, how much traffic was there and
 * when. The breakdowns (upload and download, relay and edge, managed and self-hosted) are on the Usage page. Every card is
 * a label, a figure and, on one line across the three, its quiet floor.
 */
export function UsageLimits() {
  const workspace = useWorkspace()
  const summary = useApiQuery({ ...machineSummaryQuery(workspace?.id ?? ""), enabled: Boolean(workspace) })
  const billing = useApiQuery(billingQuery(workspace))
  const [wanted, setWanted] = useShellState("usage-limits.tsx:period", "billing")
  const { period, periods, usage, waiting } = useTraffic(workspace, wanted)
  const usageHref = period === "billing" ? "/usage" : `/usage?period=${period}`

  return (
    <section className="grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
      <Card
        label="Machines"
        what="machines"
        query={summary}
        ready={Boolean(workspace)}
        skeleton={
          <Body figure={<FigureSkeleton width="w-10" note="online" />} floor={<FloorSkeleton width="w-16" />} />
        }
      >
        {summary.data && <Machines summary={summary.data} />}
      </Card>
      <Card
        label="Included traffic"
        href="/usage"
        what="the included traffic"
        query={billing}
        ready={Boolean(workspace)}
        skeleton={
          <Body figure={<FigureSkeleton width="w-28" note="left" />} floor={<FloorSkeleton width="w-40" />}>
            <div className="h-1.5 rounded-full bg-foreground/10" />
          </Body>
        }
      >
        {billing.data && <Included billing={billing.data} />}
      </Card>
      <Card
        label="Bandwidth"
        href={usageHref}
        action={<PeriodMenu value={period} options={periods} onChange={setWanted} />}
        what="bandwidth"
        query={waiting}
        ready={Boolean(workspace)}
        className="sm:col-span-2"
        skeleton={
          <Bandwidth>
            <FigureSkeleton width="w-28" />
          </Bandwidth>
        }
      >
        {usage.data && (
          <Bandwidth usage={usage.data} stale={usage.isPlaceholderData}>
            <Figure>{formatBytes(usage.data.totals.upload_bytes + usage.data.totals.download_bytes)}</Figure>
          </Bandwidth>
        )}
      </Card>
    </section>
  )
}

/** The machines that can be reached now, and quietly the rest. Clicking either filters the table below; again clears it. */
function Machines({ summary }: { summary: MachineSummary }) {
  const [query, setQuery] = useMachineQuery()
  const { status } = parseQuery(query).filters
  const online = summary.by_state.online
  const offline = summary.total - online
  const filter = (value: "online" | "offline") => ({
    type: "button" as const,
    "aria-pressed": status === value,
    title: status === value ? "Show all machines" : `Show ${value} machines`,
    onClick: () => {
      setQuery(withFilter(query, "status", status === value ? undefined : value))
      document.getElementById("machines-table")?.scrollIntoView({ behavior: "smooth", block: "nearest" })
    },
    className: cn(
      "rounded-sm underline-offset-4 decoration-foreground/30 outline-none hover:text-foreground hover:underline focus-visible:ring-2 focus-visible:ring-ring/30",
      status === value && "text-foreground underline",
    ),
  })
  return (
    <Body
      figure={
        <button {...filter("online")} className={cn(filter("online").className, "flex items-baseline gap-2")}>
          <Figure>{formatCount(online)}</Figure>
          <Note>online</Note>
        </button>
      }
      floor={
        offline > 0 ? (
          <button {...filter("offline")}>{formatCount(offline)} offline</button>
        ) : summary.total > 0 ? (
          "None offline"
        ) : (
          "None added yet"
        )
      }
    />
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

/**
 * What is left of this period's included traffic (through Paperboat's own relays and edges; direct and self-hosted traffic
 * is never counted), or the reduced speed once it is used up: nothing is cut off.
 */
function Included({ billing }: { billing: BillingWorkspace }) {
  const fair = fairUse(billing)
  const time = useTimeFormat()
  if (!fair || fair.ownEdges)
    return (
      <Body
        figure={
          <>
            <Figure>{fair ? "Unlimited" : formatBytes(billing.usage_bytes)}</Figure>
            {!fair && <Note>used</Note>}
          </>
        }
        floor={fair ? "On your own edges" : "No limit"}
      />
    )
  return (
    <Body
      figure={
        <>
          <Figure>{fair.throttled ? "Slowed" : amountOf(Math.max(0, fair.amount - fair.used))}</Figure>
          <Note>{fair.throttled ? `to ${formatSpeed(fair.mbit)}` : "left"}</Note>
        </>
      }
      floor={`${usedOf(fair.used, fair.amount)}${fair.ends ? `, resets ${time.date(fair.ends, "day")}` : ""}`}
      data={{ "data-fair-use-card": true, "data-throttled": fair.throttled }}
    >
      <AllowanceBar fair={fair} />
    </Body>
  )
}

/** The period's total and when it flowed. Without `usage`, the same card with nothing measured yet. */
function Bandwidth({ usage, stale, children }: { usage?: Usage; stale?: boolean; children: React.ReactNode }) {
  const traffic = usage && trafficBreakdown(usage.totals, "all")
  // Nothing measured, nothing to name.
  const named = traffic && traffic.upload + traffic.download === 0 ? [] : namedPaths(traffic?.byPath)
  return (
    <div className={cn("flex flex-1 flex-col justify-between gap-3 transition-opacity", stale && "opacity-60")}>
      <div className="flex flex-wrap items-baseline justify-between gap-x-6 gap-y-1">
        {children}
        <span className="flex gap-4 text-xs">
          {named.map((path) => (
            <PathName key={path.mode} path={path} />
          ))}
        </span>
      </div>
      {usage ? (
        <TrafficChart buckets={bucketsOf(usage, "all")} className="h-16" />
      ) : (
        <TrafficChartFrame className="h-16" />
      )}
    </div>
  )
}

/** A card's figure on top, its floor at the bottom, and what belongs to the floor just above it. */
function Body({
  figure,
  floor,
  data,
  children,
}: {
  figure: React.ReactNode
  floor: React.ReactNode
  data?: Record<string, unknown>
  children?: React.ReactNode
}) {
  return (
    <div className="flex flex-1 flex-col justify-between gap-3" {...data}>
      <span className="flex items-baseline gap-2">{figure}</span>
      <div className="flex flex-col gap-2.5">
        {children}
        <span className="flex h-4 items-center text-xs whitespace-nowrap text-muted-foreground">{floor}</span>
      </div>
    </div>
  )
}

function Figure({ children }: { children: React.ReactNode }) {
  return (
    <span className="shrink-0 font-heading text-3xl font-semibold tracking-tight whitespace-nowrap text-foreground">
      {children}
    </span>
  )
}
const Note = ({ children }: { children: React.ReactNode }) => (
  <span className="text-sm whitespace-nowrap text-muted-foreground">{children}</span>
)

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
    // The tallest body (the chart) sets one height for the three, loading and loaded, so nothing moves when data arrives.
    <div className={cn("flex min-h-37 flex-col gap-3 surface p-5 lg:min-h-52", className)}>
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
        <LoadError what={what} error={query.error} retry={() => void query.refetch()} className="flex-1 py-0" />
      ) : (
        children
      )}
    </div>
  )
}

/** A number placeholder on the figure's 36 px line, with the word that follows it. */
function FigureSkeleton({ width, note }: { width: string; note?: string }) {
  return (
    <span className="flex h-9 items-center gap-2">
      <Skeleton className={cn("h-6 bg-foreground/10", width)} />
      {note && <Note>{note}</Note>}
    </span>
  )
}
const FloorSkeleton = ({ width }: { width: string }) => <Skeleton className={cn("h-2.5 bg-foreground/10", width)} />
