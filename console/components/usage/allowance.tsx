"use client"

import { trafficBreakdown, usageSinceQuery, useApiQuery } from "@/lib/api"
import { usageWindowStart, type BillingWorkspace, type fairUse } from "@/lib/billing"
import { formatBytes } from "@/lib/format"
import { loadState } from "@/lib/load-state"
import { cn } from "@/lib/utils"
import { KeptWidth } from "@/components/kept"
import { TextButton } from "@/components/text-button"

type Fair = NonNullable<ReturnType<typeof fairUse>>

/** The hosted allowance's two kinds of traffic, in the traffic chart's colours. */
const kinds = [
  { key: "relay", label: "Relay", dot: "bg-path-relay" },
  { key: "edge", label: "Edge", dot: "bg-path-edge" },
] as const

/** This period's traffic through Paperboat's hosted relays and edges, from the start the allowance counts from. */
export function useHostedSplit(billing: BillingWorkspace | undefined, workspace: string) {
  const usage = useApiQuery(usageSinceQuery(workspace, billing ? usageWindowStart(billing) : ""))
  return {
    byPath: usage.data && trafficBreakdown(usage.data.totals, "managed").byPath,
    state: loadState(usage),
    retry: (): void => void usage.refetch(),
    retrying: usage.isFetching,
  }
}
type Split = ReturnType<typeof useHostedSplit>

/** The split before it is known. */
export const allowanceLoading: Split = { byPath: undefined, state: "loading", retry: () => {}, retrying: false }

/** The used part of the pool; with a `split`, by relay and edge. */
export function AllowanceBar({ fair, split }: { fair: Fair; split?: Split["byPath"] }) {
  const hosted = split ? split.relay + split.edge : 0
  return (
    <div
      role="meter"
      aria-label="Included traffic used"
      aria-valuemin={0}
      aria-valuemax={fair.amount}
      aria-valuenow={Math.min(fair.used, fair.amount)}
      className="flex h-1.5 overflow-hidden rounded-full bg-foreground/10"
    >
      {split && hosted > 0 ? (
        kinds.map(({ key, label, dot }) => (
          <div
            key={key}
            title={`${label} ${formatBytes(split[key])}`}
            className={dot}
            style={{ width: `${(fair.share * 100 * split[key]) / hosted}%` }}
          />
        ))
      ) : (
        <div
          className={cn("rounded-full", fair.throttled ? "bg-warning" : "bg-primary")}
          style={{ width: `${fair.share * 100}%` }}
        />
      )}
    </div>
  )
}

export function AllowanceLegend({ split }: { split: Split }) {
  if (split.state === "failed") {
    return (
      <div className="flex items-center gap-2 text-xs whitespace-nowrap text-muted-foreground">
        Couldn’t load the split.
        <TextButton
          className="underline underline-offset-4 hover:underline"
          disabled={split.retrying}
          onClick={split.retry}
        >
          {split.retrying ? "Retrying…" : "Retry"}
        </TextButton>
      </div>
    )
  }
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs whitespace-nowrap text-muted-foreground">
      {kinds.map(({ key, label, dot }) => (
        <span key={key} className="flex items-center gap-1.5">
          <span className={cn("size-2 shrink-0 rounded-[2px]", dot)} />
          {label}
          {split.byPath ? (
            <KeptWidth name={`legend-${key}`}>
              <span className="text-foreground tabular-nums">{formatBytes(split.byPath[key])}</span>
            </KeptWidth>
          ) : (
            <KeptWidth name={`legend-${key}`} className="h-2.5 w-10 bg-foreground/10" />
          )}
        </span>
      ))}
    </div>
  )
}
