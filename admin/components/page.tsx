import { useEffect } from "react"
import { CommandSearch } from "@/components/command-search"
import { CopyText, copyShown } from "@/components/copy-button"
import { Detail } from "@/components/detail"
import { Crumb, CrumbLink, HeaderBar } from "@/components/header-bar"
import { ProblemsBell } from "@/components/problems/bell"
import { PageMain, PageTitle } from "@/components/page-main"
import { PageTabs, tabPanelProps, type PageTab } from "@/components/page-tabs"
import { SectionHeading } from "@/components/section"
import { KeptWidth, useKeptHeight } from "@/components/kept"
import { useCount, useKeepCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"
import { TextSkeleton } from "@/components/skeletons"

/** A page: its crumbs and search, and the one content column. A record's page passes `parent`. */
export function Page({
  title,
  parent,
  children,
}: {
  title?: React.ReactNode
  parent?: { href: string; title: string }
  children: React.ReactNode
}) {
  return (
    <>
      <HeaderBar
        actions={
          <>
            <ProblemsBell />
            <CommandSearch />
          </>
        }
      >
        {parent && <CrumbLink href={parent.href}>{parent.title}</CrumbLink>}
        <Crumb>{title ?? <TextSkeleton className="w-24" />}</Crumb>
      </HeaderBar>
      <PageMain className="flex flex-col gap-8">{children}</PageMain>
    </>
  )
}

/** The top of a record: its name, one line of facts, and what can be done with it. */
export function RecordHeader({
  title,
  facts,
  known = title !== undefined,
  titleLine = "text-2xl",
  children,
}: {
  title?: React.ReactNode
  facts: React.ReactNode[]
  /** All facts are there; usually when the title is. */
  known?: boolean
  /** The line of a title that is no PageTitle. */
  titleLine?: string
  children?: React.ReactNode
}) {
  const shown = facts.filter(Boolean)
  const loading = !known
  // On a phone they take more than one line.
  const [line, height = 22] = useKeptHeight("facts", !loading)
  // How far to the right they reach, which KeptWidth reads.
  const keepCount = useKeepCount()
  useEffect(() => {
    const el = line.current
    if (loading || !el?.childElementCount) return
    const right = Math.max(...[...el.children].map((fact) => fact.getBoundingClientRect().right))
    keepCount("{path}:width-facts", Math.round(right - el.getBoundingClientRect().left))
  })
  return (
    <header className="flex flex-wrap items-start gap-x-4 gap-y-3">
      <div className="flex min-w-0 flex-1 basis-60 flex-col gap-1">
        {typeof title === "string" || !title ? (
          <PageTitle>{title ?? <TextSkeleton line={titleLine} className="w-48" />}</PageTitle>
        ) : (
          title
        )}
        <div ref={line} className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-sm text-muted-foreground">
          {loading
            ? Array.from({ length: Math.max(1, Math.round((height + 2) / 24)) }, (_, row) => (
                <span key={`loading-${row}`} className="flex h-[1lh] w-full items-center">
                  <KeptWidth name="facts" className="h-[0.8em] w-72 max-w-full" />
                </span>
              ))
            : shown.map((fact, index) => (
                <span key={index} className="flex max-w-full min-w-0 items-center">
                  <span className="min-w-0 truncate" title={typeof fact === "string" ? fact : undefined}>
                    {fact}
                  </span>
                  {index < shown.length - 1 && (
                    <span aria-hidden className="ml-2 shrink-0">
                      ·
                    </span>
                  )}
                </span>
              ))}
        </div>
      </div>
      {children && <div className="flex shrink-0 items-center gap-2">{children}</div>}
    </header>
  )
}

export type Attention = { key: string; title: React.ReactNode; detail?: React.ReactNode; action?: React.ReactNode }

/**
 * What is wrong with a record, above everything else; nothing when nothing is. Until all of it is known (`ready`) it keeps
 * the room of what was wrong last time.
 */
export function NeedsAttention({
  items,
  ready,
  name = "attention",
}: {
  items: (Attention | false | undefined | null)[]
  ready: boolean
  /** Where a page has more than one. */
  name?: string
}) {
  const known = items.filter((item): item is Attention => Boolean(item))
  const count = useCount(name, ready ? known.length : undefined)
  const [box, height] = useKeptHeight(name, ready && count > 0)
  if (count === 0) return null
  const shown: Attention[] = ready
    ? known
    : Array.from({ length: count }, (_, n) => ({
        key: `${n}`,
        title: <TextSkeleton className="w-40" />,
        detail: <TextSkeleton className="w-72" />,
      }))
  return (
    <section
      ref={box}
      style={ready ? undefined : { height }}
      className="flex flex-col divide-y divide-warning/15 overflow-hidden rounded-lg bg-warning/10"
      aria-label="Needs attention"
      data-needs-attention
    >
      {shown.map((item) => (
        <div key={item.key} className="flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3 text-sm">
          <div className="flex min-w-0 flex-1 basis-60 flex-col gap-0.5">
            <div className="font-medium">{item.title}</div>
            {item.detail && <div className="text-muted-foreground">{item.detail}</div>}
          </div>
          {item.action}
        </div>
      ))}
    </section>
  )
}

/** A tab bar and what it switches. */
export function Tabbed<Id extends string>({
  label,
  tabs,
  value,
  onChange,
  children,
}: {
  label: string
  tabs: readonly PageTab<Id>[]
  value: Id
  onChange: (id: Id) => void
  children: React.ReactNode
}) {
  return (
    <div className="flex flex-col gap-6">
      <PageTabs label={label} tabs={tabs} value={value} onChange={onChange} />
      <div {...tabPanelProps(value)} className="flex min-w-0 flex-col gap-10">
        {children}
      </div>
    </div>
  )
}

/** A titled part of a page; `info` explains it, `action` sits at the right of the heading. */
export function Panel({
  title,
  info,
  children,
  action,
}: {
  title: string
  info?: React.ReactNode
  children: React.ReactNode
  action?: React.ReactNode
}) {
  return (
    <section className="flex min-w-0 flex-col gap-3">
      <SectionHeading title={title} info={info ? { title, body: info } : undefined} action={action} />
      {children}
    </section>
  )
}

/** An ID, a code or a path among the facts: one line, whole on hover, copied with a click. */
export const Copied = ({ value }: { value: string }) => (
  <CopyText value={value} title={value} className={`font-mono text-code ${copyShown}`} />
)

/** A value of a record that is still loading, on the line of the value. */
export const FactSkeleton = ({ className = "w-32" }: { className?: string }) => <TextSkeleton className={className} />

/** `count` lines of a record whose labels depend on it. */
export const loadingFacts = (count: number): Fact[] =>
  Array.from({ length: count }, (_, n) => [
    `${n}`,
    <FactSkeleton key={n} />,
    false,
    <FactSkeleton key={n} className="w-24" />,
  ])

export type Fact =
  [label: string, value: React.ReactNode, sentence?: boolean, shown?: React.ReactNode] | false | undefined | null

/** Label and value rows of one record (a fourth part stands for the label while that is unknown), two columns on a wide screen unless they stand in a dialog (`single`). */
export function Facts({ rows, single }: { rows: Fact[]; single?: boolean }) {
  return (
    <dl className={cn("grid grid-cols-1 border-t border-divider", !single && "sm:grid-cols-2 sm:gap-x-10")}>
      {rows.map(
        (row) =>
          row && (
            <Detail key={row[0]} label={row[3] ?? row[0]} sentence={row[2]}>
              {row[1]}
            </Detail>
          ),
      )}
    </dl>
  )
}
