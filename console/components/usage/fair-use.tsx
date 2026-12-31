"use client"

import Link from "next/link"
import { useFeature } from "@/lib/features"
import { useBilling, fairUse, formatSpeed } from "@/lib/billing"
import { useWorkspace } from "@/lib/api"
import { formatBytes } from "@/lib/format"
import { loadState } from "@/lib/load-state"
import { AllowanceBar, AllowanceLegend, allowanceLoading, useHostedSplit } from "@/components/usage/allowance"
import { useTimeFormat } from "@/lib/use-time-format"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { InfoTip } from "@/components/info-tip"

type Fair = NonNullable<ReturnType<typeof fairUse>>

/** What the allowance covers and what happens past it: the card's one explanation, kept in its ⓘ. */
function explanation(fair: Fair) {
  if (fair.ownEdges)
    return "Traffic through your own edges and relays is never counted or limited. Tunnels on them have no plan limits."
  const seats = fair.seats
    ? ` (${formatBytes(fair.seats.perSeat)} × ${fair.seats.count} seat${fair.seats.count === 1 ? "" : "s"}, shared by the team)`
    : ""
  return `${formatBytes(fair.amount)} a month${seats}, shared by tunnels and relayed connections, plus files uploaded through a console terminal. Direct connections and terminal typing are not counted. Past it, speed drops to ${formatSpeed(fair.mbit)} until the next billing date; nothing is cut off or billed extra. Until then relays run at up to ${formatSpeed(fair.relay.mbit)}, edges at full speed.`
}

/**
 * Traffic through Paperboat's edges and relays (one pool): what is included, what is used of it and, past it, the reduced speed and when full
 * speed returns. Never an error: nothing is cut off. Adding bandwidth or changing plan lifts it at once. A workspace on its own
 * edges is told it has no limits.
 */
export function FairUse() {
  const workspace = useWorkspace()
  const billing = useBilling(workspace)
  const sells = useFeature("billing")
  const time = useTimeFormat()
  const split = useHostedSplit(billing.data, workspace?.id ?? "")
  if (!sells || loadState(billing) === "failed") return null
  const data = billing.data
  if (!workspace || !data) return <FairUseSkeleton />
  const fair = fairUse(data)
  if (!fair) return null
  const until = fair.ends ? time.date(fair.ends, "day") : undefined
  const canBuy = data.can_manage
  const nearly = !fair.ownEdges && (fair.throttled || fair.share >= 0.8)
  return (
    <section
      data-fair-use
      data-throttled={fair.throttled}
      data-own-edges={fair.ownEdges}
      aria-label="Included traffic"
      className="flex flex-col gap-2 surface px-4 py-3"
    >
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 text-sm">
        <span className="flex items-center gap-1.5 whitespace-nowrap">
          {fair.ownEdges ? (
            <span className="font-medium">Unlimited</span>
          ) : fair.throttled ? (
            <span
              className="font-medium"
              data-fair-use-state
            >{`Slowed to ${formatSpeed(fair.mbit)}${until ? ` until ${until}` : ""}`}</span>
          ) : (
            <>
              <span className="font-medium tabular-nums">{formatBytes(Math.max(0, fair.amount - fair.used))}</span>
              <span className="text-muted-foreground" data-fair-use-state>{`left of ${formatBytes(fair.amount)}`}</span>
            </>
          )}
          <InfoTip label="About hosted traffic">
            <span className="font-medium">What counts</span>
            <span className="text-muted-foreground">{explanation(fair)}</span>
          </InfoTip>
        </span>
        {!fair.ownEdges && (
          <span className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
            <AllowanceLegend split={split} />
            {until && <span className="whitespace-nowrap">Resets {until}</span>}
          </span>
        )}
      </div>
      {!fair.ownEdges && <AllowanceBar fair={fair} split={split.byPath} />}
      {nearly && canBuy && (
        <div className="flex flex-wrap items-center gap-2">
          {!data.granted && (
            <Button size="lg" nativeButton={false} render={<Link href="/billing" />}>
              Add bandwidth
            </Button>
          )}
          <Button size="lg" variant="outline" nativeButton={false} render={<Link href="/billing" />}>
            {data.granted ? "Subscribe" : "Change plan"}
          </Button>
        </div>
      )}
      {nearly && !canBuy && (
        <p className="text-xs text-muted-foreground">Ask the owner or a billing admin to add bandwidth.</p>
      )}
    </section>
  )
}

/** The card with its fixed words, and placeholders for the figures. */
function FairUseSkeleton() {
  return (
    // A server someone runs themselves includes no traffic, which its first HTML can say already.
    <section aria-label="Included traffic" className="flex flex-col gap-2 surface px-4 py-3 in-data-self-hosted:hidden">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 text-sm">
        <Skeleton className="my-1 h-3 w-36" />
        <span className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
          <AllowanceLegend split={allowanceLoading} />
          <span className="flex items-center gap-1 whitespace-nowrap">
            Resets <Skeleton className="h-2.5 w-9" />
          </span>
        </span>
      </div>
      <div className="h-1.5 rounded-full bg-foreground/10" />
    </section>
  )
}
