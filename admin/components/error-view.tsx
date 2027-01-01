"use client"

import { useCount } from "@/lib/last-count"
import { useState } from "react"
import { ArrowSquareOutIcon } from "@phosphor-icons/react"
import { Button } from "@/components/button"
import { errorWords } from "@/components/customers/errors"
import { Details } from "@/components/details"
import { RecordLink, userHref } from "@/components/links"
import { Facts, FactSkeleton, loadingFacts, type Fact } from "@/components/page"
import { KeptPart, KeptWidth, useKeptHeight } from "@/components/kept"
import { Time } from "@/components/time"
import { useApiQuery, type Data, type Schemas } from "@/lib/api"
import { firstFrames } from "@/lib/tracker"
import { TextSkeleton } from "@/components/skeletons"

/* One failure, the same on a reference's page and on an error tracker issue's: the facts that place it, the error's own
 * words, the stack, what happened before it, and the rest folded away. What is not known has no row and no heading. */

export type TrackerDetail = Schemas["SentryDetail"]
type Frame = TrackerDetail["frames"][number]

/** How many lines of the stack a pending answer keeps the place of on a first visit. */
const held = 5

/** What the page's first error had the last time, so that it loads as high. */
function useHeld(
  first: { said: number },
  now?: { glance: number; said: number; stack: number; more: boolean; rare: boolean },
) {
  return {
    glance: useCount("glance", now?.glance, 4),
    said: useCount("said", now?.said, first.said),
    stack: useCount("stack", now?.stack, held),
    more: useCount("more", now && Number(now.more), 1) === 1,
    rare: useCount("rare", now && Number(now.rare), 1) === 1,
  }
}

export function ErrorView({
  glance,
  said: words,
  frames,
  breadcrumbs = [],
  rare,
  pending,
  problem,
  main,
}: {
  /** The page's first one, whose measures are kept. */
  main?: boolean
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
  // A joined error names the same types again and again: once says it.
  const said = [...new Set(words)]
  const [all, setAll] = useState(false)
  const first = firstFrames(frames)
  const ours = frames.findIndex((frame) => frame.in_app)
  const last = useHeld(
    // Most often the error tracker has one line more.
    { said: said.length + 1 },
    main && !pending
      ? {
          glance: glance.filter(Boolean).length,
          said: said.length,
          stack: first.length,
          more: first.length < frames.length,
          rare: rare.some(Boolean),
        }
      : undefined,
  )
  const saying = pending ? Math.max(0, last.said - said.length) : 0
  const [says, height] = useKeptHeight<HTMLUListElement>("said", Boolean(main) && !pending)
  return (
    <div className="flex min-w-0 flex-col gap-4">
      <Facts rows={glance} />
      {said.length + saying > 0 && (
        <ul
          ref={says}
          style={main && pending ? { height } : undefined}
          className="flex flex-col surface rounded-lg px-3 py-2 font-mono text-code wrap-anywhere"
        >
          {/* The error tracker's own words come before what the server recorded. */}
          {Array.from({ length: saying }, (_, i) => (
            <li key={`held-${i}`} className="flex-1">
              <TextSkeleton line="text-code" className="w-80" />
            </li>
          ))}
          {/* Counted from the last: what comes before a line does not make it another one. */}
          {said.map((line, i) => (
            <li key={said.length - i}>{line}</li>
          ))}
        </ul>
      )}
      {(frames.length > 0 || (pending && last.stack > 0)) && (
        <Part title="Stack">
          <Lines label="Stack">
            {(all ? frames : first).map((frame, i) => (
              <li
                // Another line of code is another row, also in the same place.
                key={`${frame.file}:${frame.line}:${i}`}
                className={i === ours ? "font-medium" : frame.in_app ? undefined : "text-muted-foreground"}
              >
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
              Array.from({ length: Math.max(last.stack - first.length, 0) }, (_, i) => (
                <li key={`held-${i}`}>
                  <TextSkeleton line="text-code" className="w-60" />
                </li>
              ))}
          </Lines>
          {!all && (pending ? last.more : first.length < frames.length) && (
            <Button variant="secondary" className="w-fit" disabled={pending} onClick={() => setAll(true)}>
              Show all {!pending && frames.length}
            </Button>
          )}
        </Part>
      )}
      {problem}
      {main && pending && breadcrumbs.length === 0 && <KeptPart name="before" />}
      {breadcrumbs.length > 0 && (
        <Kept main={main}>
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
        </Kept>
      )}
      {rare.some(Boolean) && <Details rows={rare} />}
    </div>
  )
}

/** What happened before the page's first error keeps its height for the next time. */
const Kept = ({ main, children }: { main?: boolean; children: React.ReactNode }) =>
  main ? <KeptPart name="before">{children}</KeptPart> : children

/** The view before anything is known: its labels, then the places of what the page had the last time. */
export function ErrorLoading({ labels }: { labels: string[] }) {
  const { glance } = useHeld({ said: 1 })
  return (
    <section className="flex min-w-0 flex-col gap-3">
      <div className="flex min-h-8 items-center">
        <TextSkeleton className="w-48" />
      </div>
      <ErrorView
        glance={[
          ...labels.slice(0, glance).map((label): Fact => [label, <FactSkeleton key={label} className="w-24" />]),
          ...loadingFacts(Math.max(0, glance - labels.length)),
        ]}
        said={[]}
        frames={[]}
        rare={[]}
        pending
        main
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

/** Who an error was shown to; the page's own header waits for them so that it is drawn once. */
export const useAccount = (id?: string) =>
  useApiQuery<Data<"/v1/admin/accounts/{account_id}">>(
    ["account", id],
    id ? `/v1/admin/accounts/${encodeURIComponent(id)}` : null,
  )

export const ShownToLoading = () => (
  <span className="inline-flex h-[1lh] items-center align-bottom">
    <KeptWidth name="shown-to" className="h-3 w-80" />
  </span>
)

/** Who was shown the error, for the line under its title. */
export function ShownTo({ id }: { id: string }) {
  const user = useAccount(id)
  const u = user.data
  return (
    <>
      Shown to{" "}
      {u || user.isError ? (
        <KeptWidth name="shown-to">
          <RecordLink href={userHref(id)}>
            {u ? u.display_name || u.primary_email || "Deleted user" : "a user"}
          </RecordLink>
          {u?.display_name && u.primary_email && <span className="text-muted-foreground"> ({u.primary_email})</span>}
        </KeptWidth>
      ) : (
        <ShownToLoading />
      )}
    </>
  )
}

/** `href` is missing while it is not known. */
export function TrackerLink({ href }: { href?: string }) {
  return (
    <Button
      variant="outline"
      nativeButton={false}
      disabled={!href}
      render={<a href={href} target="_blank" rel="noopener noreferrer" />}
    >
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
