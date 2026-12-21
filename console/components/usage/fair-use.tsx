"use client"

import { InfoIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { billingQuery, fairUse, formatSpeed } from "@/lib/billing"
import { useApiQuery, useWorkspace } from "@/lib/api"
import { formatBytes } from "@/lib/format"
import { loadState } from "@/lib/load-state"
import { AllowanceBar, AllowanceHeadline, AllowanceLegend, useHostedSplit } from "@/components/usage/allowance"
import { useTimeFormat } from "@/lib/use-time-format"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

type Fair = NonNullable<ReturnType<typeof fairUse>>

/** What the allowance covers and what happens past it: the card's one explanation, kept in its ⓘ. */
function explanation(fair: Fair) {
  if (fair.ownEdges)
    return "Traffic through your own edges and relays is never counted or limited. Previews and tunnels on them have no plan limits."
  const seats = fair.seats
    ? ` (${formatBytes(fair.seats.perSeat)} × ${fair.seats.count} seat${fair.seats.count === 1 ? "" : "s"}, shared by the team)`
    : ""
  return `${formatBytes(fair.amount)} a month${seats}, shared by previews, tunnels and relayed connections, plus files uploaded through a console terminal. Direct connections and terminal typing are not counted. Past it, speed drops to ${formatSpeed(fair.mbit)} until the next billing date; nothing is cut off or billed extra. Until then relays run at up to ${formatSpeed(fair.relay.mbit)}, edges at full speed.`
}

/**
 * Traffic through Paperboat's edges and relays (one pool): what is included, what is used of it and, past it, the reduced speed and when full
 * speed returns. Never an error: nothing is cut off. Adding bandwidth or changing plan lifts it at once. A workspace on its own
 * edges is told it has no limits.
 */
export function FairUse() {
  const workspace = useWorkspace()
  const billing = useApiQuery(billingQuery(workspace))
  const time = useTimeFormat()
  const split = useHostedSplit(billing.data, workspace?.id ?? "")
  if (!workspace || loadState(billing) === "failed") return null
  const data = billing.data
  if (!data) return <Skeleton className="h-36 w-full" />
  const fair = fairUse(data)
  if (!fair) return null
  const until = fair.ends ? time.date(fair.ends, "day") : undefined
  const canBuy = workspace.kind === "personal" || workspace.role === "owner" || workspace.role === "admin"
  const nearly = !fair.ownEdges && (fair.throttled || fair.share >= 0.8)
  return (
    <section
      data-fair-use
      data-throttled={fair.throttled}
      data-own-edges={fair.ownEdges}
      aria-label="Hosted allowance"
      className="surface-pattern flex flex-col gap-3 p-5"
    >
      <div className="flex items-center justify-between gap-3 text-xs text-muted-foreground">
        <span className="flex items-center gap-1.5 font-medium">
          Hosted traffic
          <Tooltip>
            <TooltipTrigger
              render={<span className="inline-flex hover:text-foreground" aria-label="About hosted traffic" />}
            >
              <InfoIcon className="size-3.5" />
            </TooltipTrigger>
            <TooltipContent className="flex max-w-80 flex-col items-start gap-1 py-2">
              <span className="font-medium">What counts</span>
              <span className="opacity-80">{explanation(fair)}</span>
            </TooltipContent>
          </Tooltip>
        </span>
        {!fair.ownEdges && <span>This billing month{until && ` · resets ${until}`}</span>}
      </div>
      {fair.ownEdges ? (
        <span className="font-heading text-3xl font-semibold tracking-tight">Unlimited</span>
      ) : (
        <>
          <AllowanceHeadline fair={fair} until={until} speed={formatSpeed(fair.mbit)} />
          <div className="flex flex-col gap-2.5">
            <AllowanceBar fair={fair} split={split.byPath} />
            <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1 text-sm text-muted-foreground">
              <span className="tabular-nums">{`${formatBytes(fair.used)} of ${formatBytes(fair.amount)}`}</span>
              <AllowanceLegend split={split} />
            </div>
          </div>
        </>
      )}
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
      {nearly && !canBuy && <p className="text-xs text-muted-foreground">Ask an owner or admin to add bandwidth.</p>}
    </section>
  )
}
