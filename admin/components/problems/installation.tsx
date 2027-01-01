"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import Link from "next/link"
import { Button } from "@/components/button"
import { ErrorBlock } from "@/components/error-block"
import { errorToastOf } from "@/components/error-reference"
import { OneLine } from "@/components/one-line"
import { NeedsAttention, Panel } from "@/components/page"
import { ActionMenu } from "@/components/row-menu"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { Skeleton } from "@/components/ui/skeleton"
import { ApiError, operatorAction, useApiQuery, type Data, type Schemas } from "@/lib/api"
import { idempotencyKey } from "@/lib/request"
import { useCount } from "@/lib/last-count"
import { useNow } from "@/lib/use-now"
import { cn } from "@/lib/utils"

type Problems = Data<"/v1/admin/problems">
type Problem = Schemas["InstallationProblem"]

const levels = { now: "bg-destructive", today: "bg-warning", later: "bg-muted-foreground/35" }
const row = "flex min-h-12 items-center gap-3 border-b border-divider py-2 text-sm"

/** What the server itself finds wrong with its own installation; nothing where the server does not look. */
export function InstallationProblems() {
  const query = useApiQuery<Problems>(["installation-problems"], "/v1/admin/problems", 30_000)
  const here = !(query.error instanceof ApiError && query.error.code === "not_on_this_server")
  const openCount = useCount("installation-open", query.data?.open.length, 1)
  const fixedCount = useCount("installation-fixed", query.data?.fixed.length)
  // Remembered too: a server that does not look has no such part, also not while the page loads.
  const looks = useCount("installation", query.data ? 1 : here ? undefined : 0, 1) > 0
  if (!looks || !here) return null
  const data = query.data
  return (
    <>
      <NeedsAttention
        ready={!query.isPending}
        items={[
          data !== undefined &&
            !data.mail && {
              key: "mail",
              title: "You get no mail about problems",
              detail: "No mail server is set, so they show only in this panel.",
              action: (
                <Button size="lg" variant="outline" nativeButton={false} render={<Link href="/settings?tab=server" />}>
                  Set mail server
                </Button>
              ),
            },
        ]}
      />
      <Panel title="This installation">
        {query.isError && !data ? (
          <ErrorBlock what="the problems" error={query.error} retry={() => query.refetch()} />
        ) : (
          <>
            <ul className="border-t border-divider" data-installation-problems={data?.open.length}>
              {!data && Array.from({ length: openCount || 1 }, (_, n) => <LoadingRow key={n} />)}
              {data?.open.map((problem) => (
                <Open key={problem.problem_id} problem={problem} />
              ))}
              {data?.open.length === 0 && (
                <li className={row}>
                  <WithDot capitals before dot={<StatusDot online />}>
                    <span className="text-muted-foreground">Nothing is wrong right now.</span>
                  </WithDot>
                </li>
              )}
            </ul>
          </>
        )}
      </Panel>
      {fixedCount > 0 && (
        <Panel title="Fixed">
          <ul className="border-t border-divider">
            {!data && Array.from({ length: fixedCount }, (_, n) => <LoadingRow key={n} />)}
            {data?.fixed.map((problem) => (
              <li key={problem.problem_id} className={row}>
                <span className="size-2 shrink-0 rounded-full bg-success" aria-hidden />
                <What problem={problem} />
                {problem.ended && (
                  <span className="shrink-0 text-xs text-muted-foreground">
                    <Time iso={problem.ended} relative />
                  </span>
                )}
              </li>
            ))}
          </ul>
        </Panel>
      )}
    </>
  )
}

const LoadingRow = () => (
  <li className={row}>
    <Skeleton className="size-2 shrink-0 rounded-full" />
    <Skeleton className="h-4 w-72 max-w-full" />
  </li>
)

function What({ problem }: { problem: Problem }) {
  const link = ownPage(problem.link)
  return (
    <span className="flex min-w-0 flex-1 flex-col">
      <OneLine>
        {link ? (
          <Link
            href={link}
            className="rounded-sm font-medium outline-none hover:underline focus-visible:ring-2 focus-visible:ring-ring/30"
          >
            {problem.title}
          </Link>
        ) : (
          <span className="font-medium">{problem.title}</span>
        )}{" "}
        <span className="text-xs text-muted-foreground">{problem.detail}</span>
      </OneLine>
    </span>
  )
}

/** A link of the server's own page only: never another address. */
const ownPage = (link: string | undefined) => (link?.startsWith("/") && !link.startsWith("//") ? link : undefined)
const openPage = (link: string | undefined) =>
  ownPage(link) ? [{ key: "open", label: "Open", href: ownPage(link) }] : []

function Open({ problem }: { problem: Problem }) {
  const client = useQueryClient()
  const now = useNow()
  const muted = Boolean(problem.muted_until && Date.parse(problem.muted_until) > now)
  const mute = useMutation({
    mutationFn: (hours: number) =>
      operatorAction(
        "POST",
        `/v1/admin/problems/${encodeURIComponent(problem.problem_id)}/mute`,
        { target: problem.problem_id, key: idempotencyKey() },
        { hours },
      ),
    onSuccess: () => client.invalidateQueries({ queryKey: ["installation-problems"] }),
    onError: errorToastOf,
  })
  return (
    <li className={row} data-level={problem.level}>
      <span className={cn("size-2 shrink-0 rounded-full", levels[problem.level])} aria-hidden />
      <What problem={problem} />
      <span className="hidden shrink-0 text-xs text-muted-foreground sm:inline">
        <Time iso={problem.since} relative />
        {muted && ", no mails"}
      </span>
      <ActionMenu
        label={`Actions for ${problem.title}`}
        actions={[
          ...openPage(problem.link),
          ...(muted
            ? [{ key: "unmute", label: "Send mails again", onSelect: () => mute.mutate(0) }]
            : [
                { key: "day", label: "Say nothing for a day", onSelect: () => mute.mutate(24) },
                { key: "week", label: "Say nothing for a week", onSelect: () => mute.mutate(168) },
              ]),
        ]}
      />
    </li>
  )
}
