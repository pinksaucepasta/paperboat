"use client"

import { ArrowSquareOutIcon, CaretDownIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { ErrorBlock } from "@/components/error-block"
import { Page, Panel } from "@/components/page"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { post } from "@/lib/api"
import { formatUnseen } from "@/lib/figures"
import { PROBLEMS_STALE, useProblems, type Problem, type Watched } from "@/lib/problems"
import { useNow } from "@/lib/use-now"
import { cn } from "@/lib/utils"

const iso = (ms: number) => new Date(ms).toISOString()
const dots = { now: "bg-destructive", today: "bg-amber-500", later: "bg-muted-foreground/50", ok: "bg-success" }
const Dot = ({ tone }: { tone: keyof typeof dots }) => <span className={cn("mt-1.5 size-2 shrink-0 self-start rounded-full", dots[tone])} aria-hidden />

/** Everything wrong with Paperboat's own production, from every source: what is open, what is watched and what was fixed today. */
export default function ProblemsPage() {
  const q = useProblems()
  const now = useNow()
  const v = q.data
  return (
    <Page title="Problems">
      {q.isError ? (
        <ErrorBlock what="the problems" error={q.error} retry={() => q.refetch()} />
      ) : !v ? (
        <Skeleton className="h-48 w-full" />
      ) : !v.configured ? (
        <p className="text-sm text-muted-foreground">This panel is not connected to the status service. Set STATUS_API_URL and STATUS_ADMIN_TOKEN to connect it.</p>
      ) : (
        <div className="flex flex-col gap-8" data-problems={v.open.length}>
          {now > 0 && now - v.at > PROBLEMS_STALE && (
            <p role="alert" className="text-sm text-destructive">Last checked {formatUnseen(iso(v.at), now)} ago. The checks have stopped, so this page is out of date.</p>
          )}
          <Panel title={v.open.length ? `Open now (${v.open.length})` : "Open now"}>
            {v.open.length === 0 ? (
              <p className="text-sm text-muted-foreground">Nothing is wrong right now.</p>
            ) : (
              <ul className="border-t border-divider">{v.open.map((p) => <Open key={p.seq} p={p} now={now} />)}</ul>
            )}
          </Panel>
          <Panel title="Everything we watch">
            <div className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">{v.watched.map((w) => <Watch key={w.id} w={w} now={now} />)}</div>
          </Panel>
          {v.fixed.length > 0 && (
            <Panel title="Fixed today">
              <ul className="border-t border-divider">
                {v.fixed.map((p) => (
                  <li key={p.seq} className="flex gap-3 border-b border-divider py-2.5 text-sm">
                    <Dot tone="ok" />
                    <Text p={p} />
                    <span className="shrink-0 text-xs text-muted-foreground">lasted {formatUnseen(iso(p.since), p.ended ?? now)}</span>
                  </li>
                ))}
              </ul>
            </Panel>
          )}
        </div>
      )}
    </Page>
  )
}

function Text({ p }: { p: Problem }) {
  return (
    <span className="flex min-w-0 flex-1 flex-col break-words">
      {p.link ? (
        <a href={p.link} target="_blank" rel="noreferrer" className="self-start rounded-sm font-medium underline-offset-4 outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30">
          {p.title} <ArrowSquareOutIcon className="inline size-3.5 text-muted-foreground" aria-hidden />
        </a>
      ) : (
        <span className="font-medium">{p.title}</span>
      )}
      <span className="text-muted-foreground">{p.detail}</span>
    </span>
  )
}

function Open({ p, now }: { p: Problem; now: number }) {
  const client = useQueryClient()
  const mute = useMutation({
    mutationFn: () => post(`/status/problems/${p.seq}/mute`, { muted: !p.muted }),
    onSuccess: () => client.invalidateQueries({ queryKey: ["problems"] }),
  })
  return (
    <li className="flex gap-3 border-b border-divider py-2.5 text-sm" data-problem={p.seq} data-level={p.level}>
      <Dot tone={p.level} />
      <span className="flex min-w-0 flex-1 flex-col">
        <Text p={p} />
        {mute.isError && <span role="alert" className="text-destructive">{mute.error.message}</span>}
      </span>
      <span className="flex shrink-0 flex-col items-end gap-1">
        <span className="text-xs text-muted-foreground">{formatUnseen(iso(p.since), now)}</span>
        {p.level !== "later" && (
          <Button variant="ghost" size="sm" className="-mr-2 h-7 text-muted-foreground" disabled={mute.isPending} onClick={() => mute.mutate()}>
            {p.muted ? "Mail again" : "Stop mails"}
          </Button>
        )}
      </span>
    </li>
  )
}

function Watch({ w, now }: { w: Watched; now: number }) {
  return (
    <details className="group min-w-0 self-start border-b border-divider text-sm" data-watched={w.id}>
      <summary className="flex cursor-pointer list-none gap-3 rounded-sm py-2.5 outline-none focus-visible:ring-2 focus-visible:ring-ring/30 [&::-webkit-details-marker]:hidden">
        <Dot tone={w.open ? "now" : "ok"} />
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="font-medium">{w.title}</span>
          <span className="text-muted-foreground">{w.note}</span>
        </span>
        <CaretDownIcon className="size-4 shrink-0 self-center text-muted-foreground group-open:rotate-180" aria-hidden />
      </summary>
      <ul className="pb-2 pl-5">
        {w.rows.map((r) => (
          <li key={r.name} className="flex gap-3 py-1">
            <Dot tone={r.ok ? "ok" : "now"} />
            <span className="flex min-w-0 flex-1 flex-col break-words">
              {r.name}
              {r.note && <span className="text-xs text-muted-foreground">{r.note}</span>}
            </span>
            <span className="shrink-0 text-xs text-muted-foreground">{r.seen === null ? "never" : !now ? "" : now - r.seen < 60_000 ? "now" : `${formatUnseen(iso(r.seen), now)} ago`}</span>
          </li>
        ))}
      </ul>
    </details>
  )
}
