"use client"

import { useState } from "react"
import { ArrowSquareOutIcon } from "@phosphor-icons/react"
import { Button } from "@/components/button"
import { errorWords } from "@/components/customers/errors"
import { Details } from "@/components/details"
import { RecordLink, userHref } from "@/components/links"
import { Facts, type Fact } from "@/components/page"
import { Time } from "@/components/time"
import { Skeleton } from "@/components/ui/skeleton"
import { useApiQuery, type Data, type Schemas } from "@/lib/api"
import { firstFrames } from "@/lib/tracker"
import { TextSkeleton } from "@/components/skeletons"

/* One failure, the same on a reference's page and on an error tracker issue's: the facts that place it, the error's own
 * words, the stack, what happened before it, and the rest folded away. What is not known has no row and no heading. */

export type TrackerDetail = Schemas["SentryDetail"]
type Frame = TrackerDetail["frames"][number]

/** How many stack lines a pending answer keeps the place of. */
const held = 5

export function ErrorView({
  glance,
  said,
  frames,
  breadcrumbs = [],
  rare,
  pending,
  problem,
}: {
  glance: Fact[]
  /** The error's own words. */
  said: string[]
  /** The newest call first. */
  frames: Frame[]
  breadcrumbs?: TrackerDetail["breadcrumbs"]
  /** What only debugging needs. */
  rare: Fact[]
  /** The error tracker has not answered yet. */
  pending?: boolean
  /** Why it has no more than this, when the error tracker did not answer. */
  problem?: React.ReactNode
}) {
  const [all, setAll] = useState(false)
  const first = firstFrames(frames)
  const ours = frames.findIndex((frame) => frame.in_app)
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <Facts rows={glance} />
      {said.length > 0 && (
        <ul className="surface rounded-lg px-3 py-2 font-mono text-code wrap-anywhere">
          {said.map((line, i) => (
            <li key={i}>{line}</li>
          ))}
        </ul>
      )}
      {(frames.length > 0 || pending) && (
        <Part title="Stack">
          <Lines label="Stack">
            {(all ? frames : first).map((frame, i) => (
              <li key={i} className={i === ours ? "font-medium" : frame.in_app ? undefined : "text-muted-foreground"}>
                {frame.file && (
                  <span className="mr-4">
                    {frame.file}
                    {frame.line ? `:${frame.line}` : ""}
                  </span>
                )}
                {frame.function}
              </li>
            ))}
            {pending &&
              Array.from({ length: Math.max(held - first.length, 0) }, (_, i) => (
                <li key={`held-${i}`}>
                  <TextSkeleton className="w-60" />
                </li>
              ))}
          </Lines>
          {pending ? (
            <Skeleton className="h-8 w-28" />
          ) : (
            !all &&
            first.length < frames.length && (
              <Button variant="secondary" className="w-fit" onClick={() => setAll(true)}>
                Show all {frames.length}
              </Button>
            )
          )}
        </Part>
      )}
      {problem}
      {breadcrumbs.length > 0 && (
        <Part title="Before it">
          <Lines label="Before it">
            {breadcrumbs.map((crumb, i) => (
              <li key={i}>
                {crumb.time && (
                  <span className="mr-4 text-muted-foreground">
                    <Time iso={crumb.time} clock />
                  </span>
                )}
                {crumb.category && <span className="mr-4 text-muted-foreground">{crumb.category}</span>}
                {crumb.message}
              </li>
            ))}
          </Lines>
        </Part>
      )}
      {rare.some(Boolean) && <Details rows={rare} />}
    </div>
  )
}

/** The view before anything is known: its labels, and the places of the values and the stack. */
export function ErrorLoading({ labels }: { labels: string[] }) {
  return (
    <section className="flex min-w-0 flex-col gap-3">
      <div className="flex min-h-8 items-center">
        <Skeleton className="h-4 w-48" />
      </div>
      <ErrorView
        glance={labels.map((label) => [label, <Skeleton key={label} className="my-0.5 h-4 w-24" />])}
        said={[]}
        frames={[]}
        rare={[]}
        pending
      />
    </section>
  )
}

/** The tags of an event as rows, but those the page already says (`said`). */
export const tagRows = (tags: Record<string, string>, said: ReadonlySet<string>): Fact[] =>
  Object.entries(tags)
    .filter(([key, value]) => value && !said.has(key))
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([key, value]) => [
      errorWords(key),
      <span key={key} className="font-mono text-code">
        {value}
      </span>,
    ])

/** Who was shown the error, for the line under its title. */
export function ShownTo({ id }: { id: string }) {
  const user = useApiQuery<Data<"/v1/admin/accounts/{account_id}">>(
    ["account", id],
    `/v1/admin/accounts/${encodeURIComponent(id)}`,
  )
  const u = user.data
  return (
    <>
      Shown to{" "}
      <RecordLink href={userHref(id)}>{u ? u.display_name || u.primary_email || "Deleted user" : "a user"}</RecordLink>
      {u?.display_name && u.primary_email && <span className="text-muted-foreground"> ({u.primary_email})</span>}
    </>
  )
}

export function TrackerLink({ href }: { href: string }) {
  return (
    <Button variant="outline" nativeButton={false} render={<a href={href} target="_blank" rel="noopener noreferrer" />}>
      <ArrowSquareOutIcon data-icon="inline-start" />
      Open in the error tracker
    </Button>
  )
}

function Part({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-2">
      <h3 className="text-sm font-medium">{title}</h3>
      {children}
    </div>
  )
}

/** Lines of code: never wrapped, the box scrolls. */
function Lines({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div
      role="region"
      aria-label={label}
      tabIndex={0}
      className="overflow-x-auto surface rounded-lg px-3 py-2 outline-none focus-visible:ring-2 focus-visible:ring-ring/30"
    >
      <ol className="w-max font-mono text-code whitespace-nowrap">{children}</ol>
    </div>
  )
}
