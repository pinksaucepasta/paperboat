"use client"

import { ArrowSquareOutIcon, BellIcon, BellSlashIcon, CaretDownIcon, MegaphoneIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { useState } from "react"
import { ErrorBlock } from "@/components/error-block"
import { errorToastOf } from "@/components/error-reference"
import { Panel } from "@/components/page"
import { InstallationProblems } from "@/components/problems/installation"
import { LevelDot } from "@/components/problems/level-dot"
import { IncidentDialog } from "@/components/problems/status-page"
import { StuckWork } from "@/components/problems/stuck-work"
import { ActionMenu } from "@/components/row-menu"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { post, useFeature } from "@/lib/api"
import { lasted, PROBLEMS_STALE, useProblems, type Problem, type Watched } from "@/lib/problems"
import { useKeptRows } from "@/components/kept"
import { useCount } from "@/lib/last-count"
import { useNow } from "@/lib/use-now"
import { cn } from "@/lib/utils"
import { TextSkeleton } from "@/components/skeletons"

const iso = (ms: number) => new Date(ms).toISOString()
const row = "flex min-h-14 items-center gap-3 border-b border-divider py-2 text-sm"

/** Everything wrong with Paperboat's own service: what is open, what waits for a retry, what is watched, what was fixed today. */
export function OpenProblems() {
  const query = useProblems()
  const now = useNow()
  const [telling, setTelling] = useState<Problem>()
  const known = query.data?.configured ? query.data : undefined
  const openCount = useCount("open", known?.open.length, 1)
  const watchedCount = useCount("watched", known?.watched.length, 6)
  const fixedCount = useCount("fixed", known?.fixed.length)
  const [openRows, openHeight] = useKeptRows("open", Boolean(known))
  const [watchedRows, watchedHeight] = useKeptRows<HTMLDivElement>("watched", Boolean(known))
  if (!useFeature("status_page"))
    return (
      <>
        <InstallationProblems />
        <StuckWork />
      </>
    )
  if (query.isError && !query.data)
    return <ErrorBlock what="the problems" error={query.error} retry={() => query.refetch()} />
  const data = query.data
  if (data && !data.configured)
    return (
      <>
        <InstallationProblems />
        <p className="text-sm text-muted-foreground">This panel is not connected to the status service yet.</p>
        <StuckWork />
      </>
    )
  return (
    <>
      {data && now > 0 && now - data.at > PROBLEMS_STALE && (
        <p role="alert" className="text-sm text-destructive">
          The checks stopped <Time iso={iso(data.at)} relative />, so this page is out of date.
        </p>
      )}
      <InstallationProblems />
      <Panel title="Open now">
        <ul ref={openRows} className="border-t border-divider" data-problems={data?.open.length}>
          {!data && Array.from({ length: openCount || 1 }, (_, n) => <LoadingRow key={n} height={openHeight(n)} />)}
          {data?.open.map((p) => (
            <Open key={p.seq} p={p} tell={() => setTelling(p)} />
          ))}
          {data?.open.length === 0 && (
            <li className={row}>
              <WithDot capitals before dot={<StatusDot online />}>
                <span className="text-muted-foreground">Nothing is wrong right now.</span>
              </WithDot>
            </li>
          )}
        </ul>
      </Panel>
      <StuckWork />
      {watchedCount > 0 && (
        <Panel title="What is watched">
          <div ref={watchedRows} className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
            {!data &&
              Array.from({ length: watchedCount }, (_, n) => <LoadingRow key={n} as="div" height={watchedHeight(n)} />)}
            {data?.watched.map((w) => (
              <Watch key={w.id} w={w} now={now} />
            ))}
          </div>
        </Panel>
      )}
      {fixedCount > 0 && (
        <Panel title="Fixed today">
          <ul className="border-t border-divider">
            {!data && Array.from({ length: fixedCount }, (_, n) => <LoadingRow key={n} />)}
            {data?.fixed.map((p) => (
              <li key={p.seq} className={row}>
                <LevelDot tone="ok" />
                <What p={p} />
                <span className="shrink-0 text-xs text-muted-foreground">
                  Lasted {lasted((p.ended ?? data.now) - p.since)}
                </span>
              </li>
            ))}
          </ul>
        </Panel>
      )}
      {telling && <IncidentDialog about={telling} open onOpenChange={(open) => !open && setTelling(undefined)} />}
    </>
  )
}

/** A row of any of these lists while they load: a dot, a title and its line, and the time of a problem. */
const LoadingRow = ({ as: Row = "li", height }: { as?: "li" | "div"; height?: number }) => (
  <Row className={row} style={{ height }}>
    <Skeleton className="size-2 shrink-0 rounded-full" />
    <div className="min-w-0 flex-1">
      <TextSkeleton className="w-48" />
      <TextSkeleton line="text-xs" className="w-72" />
    </div>
    {Row === "li" && <Skeleton className="hidden h-2.5 w-20 sm:block" />}
  </Row>
)

function What({ p }: { p: Problem }) {
  return (
    <span className="flex min-w-0 flex-1 flex-col wrap-anywhere">
      <span className="font-medium">{p.title}</span>
      <span className="text-xs text-muted-foreground">{p.detail}</span>
    </span>
  )
}

function Open({ p, tell }: { p: Problem; tell: () => void }) {
  const client = useQueryClient()
  const mute = useMutation({
    mutationFn: () => post(`/status/problems/${p.seq}/mute`, { muted: !p.muted }),
    onSuccess: () => client.invalidateQueries({ queryKey: ["problems"] }),
    onError: errorToastOf,
  })
  return (
    <li className={row} data-problem={p.seq} data-level={p.level}>
      <LevelDot tone={p.level} />
      <What p={p} />
      <span className="hidden shrink-0 text-xs text-muted-foreground sm:inline">
        <Time iso={iso(p.since)} relative />
        {p.muted > 0 && " · no mails"}
      </span>
      {p.level === "now" && (
        <Button variant="outline" className="max-sm:hidden" onClick={tell}>
          Tell users
        </Button>
      )}
      <ActionMenu
        label={`Actions for ${p.title}`}
        actions={[
          { key: "tell", label: "Tell users", icon: MegaphoneIcon, onSelect: tell },
          ...(p.link
            ? [
                {
                  key: "open",
                  label: "Open the report",
                  icon: ArrowSquareOutIcon,
                  onSelect: () => void window.open(p.link, "_blank", "noopener"),
                },
              ]
            : []),
          ...(p.level !== "later"
            ? [
                {
                  key: "mute",
                  label: p.muted ? "Send mails again" : "Stop mails",
                  icon: p.muted ? BellIcon : BellSlashIcon,
                  onSelect: () => mute.mutate(),
                },
              ]
            : []),
        ]}
      />
    </li>
  )
}

function Watch({ w, now }: { w: Watched; now: number }) {
  return (
    <Collapsible className="group min-w-0 self-start border-b border-divider text-sm" data-watched={w.id}>
      <CollapsibleTrigger className="flex min-h-14 w-full cursor-pointer items-center gap-3 rounded-sm py-2 text-left outline-none focus-visible:ring-2 focus-visible:ring-ring/30">
        <LevelDot tone={w.open ? "now" : "ok"} />
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="font-medium">{w.title}</span>
          <span className="text-xs text-muted-foreground">{w.note}</span>
        </span>
        <CaretDownIcon className="size-4 shrink-0 text-muted-foreground group-data-open:rotate-180" aria-hidden />
      </CollapsibleTrigger>
      <CollapsibleContent render={<ul className="pb-3 pl-5" />}>
        {w.rows.map((r) => (
          <li key={r.name} className="flex gap-3 py-1">
            <LevelDot tone={r.ok ? "ok" : "now"} />
            <span className="flex min-w-0 flex-1 flex-col">
              <span className="truncate" title={r.name}>
                {r.name}
              </span>
              {r.note && <span className="text-xs wrap-anywhere text-muted-foreground">{r.note}</span>}
            </span>
            <span className="shrink-0 text-xs text-muted-foreground">
              {r.seen === null ? "Never" : now - r.seen < 60_000 ? "Now" : <Time iso={iso(r.seen)} relative />}
            </span>
          </li>
        ))}
      </CollapsibleContent>
    </Collapsible>
  )
}
