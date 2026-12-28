import { CommandSearch } from "@/components/command-search"
import { CopyText, copyShown } from "@/components/copy-button"
import { Detail } from "@/components/detail"
import { Crumb, CrumbLink, HeaderBar } from "@/components/header-bar"
import { ProblemsBell } from "@/components/problems/bell"
import { PageMain, PageTitle } from "@/components/page-main"
import { PageTabs, tabPanelProps, type PageTab } from "@/components/page-tabs"
import { SectionHeading } from "@/components/section"
import { Skeleton } from "@/components/ui/skeleton"
import { loadAhead } from "@/lib/load-later"
import { cn } from "@/lib/utils"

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
        <Crumb>{title ?? <Skeleton className="my-0.5 h-4 w-24" />}</Crumb>
      </HeaderBar>
      <PageMain className="flex flex-col gap-8">{children}</PageMain>
    </>
  )
}

/** The top of a record: its name, one line of facts, and what can be done with it. */
export function RecordHeader({
  title,
  facts,
  children,
}: {
  title?: React.ReactNode
  facts: React.ReactNode[]
  children?: React.ReactNode
}) {
  const shown = facts.filter(Boolean)
  return (
    <header className="flex flex-wrap items-start gap-x-4 gap-y-3">
      <div className="flex min-w-0 flex-1 basis-60 flex-col gap-1">
        {typeof title === "string" || !title ? (
          <PageTitle>{title ?? <Skeleton className="my-1 h-6 w-48" />}</PageTitle>
        ) : (
          title
        )}
        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-sm text-muted-foreground">
          {title === undefined ? (
            <Skeleton className="my-0.5 h-4 w-72 max-w-full" />
          ) : (
            shown.map((fact, index) => (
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
            ))
          )}
        </div>
      </div>
      {children && <div className="flex shrink-0 items-center gap-2">{children}</div>}
    </header>
  )
}

export type Attention = { key: string; title: string; detail?: React.ReactNode; action?: React.ReactNode }

/** What is wrong with a record, above everything else; nothing when nothing is. */
export function NeedsAttention({ items }: { items: (Attention | false | undefined | null)[] }) {
  const shown = items.filter((item): item is Attention => Boolean(item))
  if (shown.length === 0) return null
  return (
    <section
      className="flex flex-col divide-y divide-warning/15 rounded-lg bg-warning/10"
      aria-label="Needs attention"
      data-needs-attention
    >
      {shown.map((item) => (
        <div key={item.key} className="flex flex-wrap items-center gap-x-4 gap-y-2 px-4 py-3 text-sm">
          <div className="flex min-w-0 flex-1 basis-60 flex-col gap-0.5">
            <span className="font-medium">{item.title}</span>
            {item.detail && <span className="text-muted-foreground">{item.detail}</span>}
          </div>
          {item.action}
        </div>
      ))}
    </section>
  )
}

/** A tab bar and what it switches. `ahead` loads a tab that comes after the page, once the pointer or focus reaches it. */
export function Tabbed<Id extends string>({
  label,
  tabs,
  value,
  onChange,
  ahead,
  children,
}: {
  label: string
  tabs: readonly PageTab<Id>[]
  value: Id
  onChange: (id: Id) => void
  ahead?: Partial<Record<Id, () => Promise<unknown>>>
  children: React.ReactNode
}) {
  const reach = (event: React.SyntheticEvent) => {
    const load = ahead?.[(event.target as HTMLElement).closest<HTMLElement>("[data-tab]")?.dataset.tab as Id]
    if (load) loadAhead(load)
  }
  return (
    <div className="flex flex-col gap-6">
      <div onPointerOver={reach} onFocus={reach}>
        <PageTabs label={label} tabs={tabs} value={value} onChange={onChange} />
      </div>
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

export type Fact = [label: string, value: React.ReactNode, sentence?: boolean] | false | undefined | null

/** Label and value rows of one record, two columns on a wide screen unless they stand in a dialog (`single`). */
export function Facts({ rows, single }: { rows: Fact[]; single?: boolean }) {
  return (
    <dl className={cn("grid border-t border-divider", !single && "sm:grid-cols-2 sm:gap-x-10")}>
      {rows.map(
        (row) =>
          row && (
            <Detail key={row[0]} label={row[0]} sentence={row[2]}>
              {row[1]}
            </Detail>
          ),
      )}
    </dl>
  )
}
