"use client"

import { useState } from "react"
import { BarChart, type Bar } from "@/components/bar-chart"
import { Panel } from "@/components/page"
import { Skeleton } from "@/components/ui/skeleton"
import { formatCount } from "@/lib/format"
import { useCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"
import { TextSkeleton } from "@/components/skeletons"

/** How a number changed against the period before it; nothing when both are zero. */
export function Change({
  value,
  previous,
  points,
}: {
  value: number
  previous: number
  /** Both are percentages. */ points?: boolean
}) {
  if (value === 0 && previous === 0) return null
  if (!points && previous === 0) return <span className="text-muted-foreground">None before</span>
  const change = Math.round(points ? value - previous : ((value - previous) / previous) * 100)
  if (change === 0) return <span className="text-muted-foreground">No change</span>
  return (
    <span className={change > 0 ? "text-success" : "text-destructive"}>
      {change > 0 ? "+" : "−"}
      {formatCount(Math.abs(change))}
      {points ? " points" : "%"}
    </span>
  )
}

export type Metric = {
  id: string
  title: string
  /** What it counts, in one line. */ counts: string
  /** Undefined while it loads. */
  value?: number
  previous?: number
  chart: { title: string; bars: Bar[] }
}

/** The main numbers in one row; the chart below follows the chosen one. */
export function Metrics({ metrics }: { metrics: Metric[] }) {
  const [chosen, choose] = useState(metrics[0].id)
  const metric = metrics.find((m) => m.id === chosen) ?? metrics[0]
  return (
    <section className="flex flex-col gap-6">
      <div
        role="radiogroup"
        aria-label="Number in the chart"
        className="grid grid-cols-2 border-b border-divider sm:flex"
      >
        {metrics.map((m) => (
          <button
            key={m.id}
            type="button"
            role="radio"
            aria-checked={m.id === metric.id}
            onClick={() => choose(m.id)}
            className={cn(
              "-mb-px flex min-w-0 flex-col items-start gap-1 border-b-2 border-transparent py-3 pr-8 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/30 sm:min-w-52",
              m.id === metric.id ? "border-foreground" : "text-muted-foreground hover:text-foreground",
            )}
          >
            <span className="text-sm">{m.title}</span>
            <span className="flex items-baseline gap-2">
              {m.value === undefined || m.previous === undefined ? (
                <TextSkeleton line="text-2xl" className="w-20" />
              ) : (
                <>
                  <span className="text-2xl font-semibold tabular-nums">{formatCount(m.value)}</span>
                  <span className="text-xs">
                    <Change value={m.value} previous={m.previous} />
                  </span>
                </>
              )}
            </span>
            <span className="text-xs text-muted-foreground">{m.counts}</span>
          </button>
        ))}
      </div>
      <BarChart key={metric.id} title={metric.chart.title} bars={metric.chart.bars} className="h-48" />
    </section>
  )
}

/** The way from the first step to the last: how many got there, and the share lost since the step before. */
export function Steps({
  title,
  info,
  steps,
}: {
  title: string
  info: string
  steps: { title: string; count?: number }[]
}) {
  // The counts come from two answers: no bar has a height until all are here.
  const most = steps.every((s) => s.count !== undefined) ? Math.max(1, ...steps.map((s) => s.count ?? 0)) : undefined
  return (
    <Panel title={title} info={info}>
      <ol className="grid gap-x-6 gap-y-5 sm:grid-cols-4">
        {steps.map((step, index) => {
          const before = steps[index - 1]?.count ?? 0
          const reached = step.count ?? 0
          const lost = index > 0 && before > 0 ? Math.round((1 - reached / before) * 100) : undefined
          return (
            <li key={step.title} className="flex flex-col gap-1.5">
              <div className="flex h-24 items-end rounded-md bg-surface max-sm:h-2">
                {most !== undefined && (
                  <>
                    <div
                      className="w-full rounded-md bg-primary/70 max-sm:hidden"
                      style={{ height: `${Math.max(2, (reached / most) * 100)}%` }}
                    />
                    <div
                      className="h-2 rounded-md bg-primary/70 sm:hidden"
                      style={{ width: `${Math.max(2, (reached / most) * 100)}%` }}
                    />
                  </>
                )}
              </div>
              <span className="flex items-baseline justify-between gap-2">
                {step.count === undefined ? (
                  <TextSkeleton line="text-xl" className="w-14" />
                ) : (
                  <span className="text-lg font-semibold tabular-nums">{formatCount(step.count)}</span>
                )}
                {step.count === undefined && index > 0 && <TextSkeleton line="text-xs" className="w-12" />}
                {lost !== undefined && lost > 0 && <span className="text-xs text-muted-foreground">{lost}% lost</span>}
              </span>
              <span className="text-sm text-muted-foreground">{step.title}</span>
            </li>
          )
        })}
      </ol>
    </Panel>
  )
}

/** The top few of something, each with its share as a bar behind the name. */
export function TopList({
  title,
  info,
  empty,
  rows,
}: {
  title: string
  info: string
  empty: string
  /** Undefined while they load. */
  rows?: { name: string; count: number; note?: string }[]
}) {
  const most = Math.max(1, ...(rows ?? []).map((r) => r.count))
  const length = useCount(`top:${title}`, rows?.length, 5)
  const noted = useCount(`top-notes:${title}`, rows && Number(rows.some((r) => r.note))) === 1
  return (
    <Panel title={title} info={info}>
      {length === 0 ? (
        !rows ? (
          <div className="py-6">
            <TextSkeleton line="text-sm justify-center" className="w-32" />
          </div>
        ) : (
          <p className="py-6 text-center text-sm text-muted-foreground">{empty}</p>
        )
      ) : (
        <ul className="flex flex-col gap-1 text-sm">
          {!rows &&
            Array.from({ length }, (_, n) => (
              <li key={n} className="flex h-8 items-center gap-3 pl-2.5">
                <Skeleton className="mr-auto h-4 w-32" />
                {noted && <Skeleton className="h-3 w-8 max-sm:hidden" />}
                <span className="flex w-12 justify-end">
                  <Skeleton className="h-4 w-8" />
                </span>
              </li>
            ))}
          {rows?.map((r) => (
            <li key={r.name} className="flex h-8 items-center gap-3">
              <span className="relative flex h-full min-w-0 flex-1 items-center px-2.5">
                <span
                  aria-hidden
                  className="absolute inset-y-0 left-0 rounded-md bg-primary/10"
                  style={{ width: `${(r.count / most) * 100}%` }}
                />
                <span className="relative truncate">{r.name}</span>
              </span>
              {r.note && <span className="hidden shrink-0 text-xs text-muted-foreground sm:block">{r.note}</span>}
              <span className="w-12 shrink-0 text-right tabular-nums">{formatCount(r.count)}</span>
            </li>
          ))}
        </ul>
      )}
    </Panel>
  )
}

export const sourceName = (name: string) => (name === "$direct" ? "Typed or bookmarked" : name)

const countries =
  typeof Intl.DisplayNames === "function" ? new Intl.DisplayNames(["en"], { type: "region" }) : undefined
export const countryName = (code: string) => {
  try {
    return countries?.of(code.toUpperCase()) ?? code
  } catch {
    return code
  }
}
