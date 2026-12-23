import { CommandSearch } from "@/components/command-search"
import { Detail } from "@/components/detail"
import { Crumb, CrumbLink, HeaderBar } from "@/components/header-bar"
import { PageMain, PageTitle } from "@/components/page-main"
import { PageTabs, tabPanelProps, type PageTab } from "@/components/page-tabs"
import { SectionHeading } from "@/components/section"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"

/** A page: its crumbs and search, and the one content column. A record's page passes `parent`. */
export function Page({ title, parent, children }: { title?: React.ReactNode; parent?: { href: string; title: string }; children: React.ReactNode }) {
  return (
    <>
      <HeaderBar actions={<CommandSearch />}>
        {parent && <CrumbLink href={parent.href}>{parent.title}</CrumbLink>}
        <Crumb>{title ?? <Skeleton className="my-0.5 h-4 w-24" />}</Crumb>
      </HeaderBar>
      <PageMain className="flex flex-col gap-8">{children}</PageMain>
    </>
  )
}

/** The top of a record: its name, one line of facts, and what can be done with it. */
export function RecordHeader({ title, facts, children }: { title?: React.ReactNode; facts: React.ReactNode[]; children?: React.ReactNode }) {
  const shown = facts.filter(Boolean)
  return (
    <header className="flex flex-wrap items-start gap-x-4 gap-y-3">
      <div className="flex min-w-0 flex-1 basis-60 flex-col gap-1">
        <PageTitle>{title ?? <Skeleton className="my-1 h-6 w-48" />}</PageTitle>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-sm text-muted-foreground">
          {title === undefined ? (
            <Skeleton className="my-0.5 h-4 w-72 max-w-full" />
          ) : (
            shown.map((fact, index) => (
              <span key={index} className="flex min-w-0 items-center gap-2">
                <span className="min-w-0 wrap-anywhere">{fact}</span>
                {index < shown.length - 1 && <span aria-hidden>·</span>}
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
    <section className="flex flex-col divide-y divide-warning/15 rounded-lg bg-warning/10" aria-label="Needs attention" data-needs-attention>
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

/** A tab bar and what it switches. */
export function Tabbed<Id extends string>({ label, tabs, value, onChange, children }: { label: string; tabs: readonly PageTab<Id>[]; value: Id; onChange: (id: Id) => void; children: React.ReactNode }) {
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
export function Panel({ title, info, children, action }: { title: string; info?: React.ReactNode; children: React.ReactNode; action?: React.ReactNode }) {
  return (
    <section className="flex min-w-0 flex-col gap-3">
      <SectionHeading title={title} info={info ? { title, body: info } : undefined} action={action} />
      {children}
    </section>
  )
}

export type Fact = [label: string, value: React.ReactNode] | false | undefined | null

/** Label and value rows of one record, two columns on a wide screen unless they stand in a dialog (`single`). */
export function Facts({ rows, single }: { rows: Fact[]; single?: boolean }) {
  return (
    <dl className={cn("grid border-t border-divider max-sm:[&_time]:whitespace-normal", !single && "sm:grid-cols-2 sm:gap-x-10")}>
      {rows.map(
        (row) =>
          row && (
            <Detail key={row[0]} label={row[0]}>
              {row[1]}
            </Detail>
          ),
      )}
    </dl>
  )
}

/** The end of a record's page: what takes something away, each row with a light chip that opens its confirmation. */
export function DangerZone({ children }: { children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3" data-danger-zone>
      <SectionHeading title="Danger zone" className="text-destructive" />
      <div className="flex flex-col divide-y divide-destructive/10 rounded-lg bg-destructive/5 dark:bg-destructive/10">{children}</div>
    </section>
  )
}

export function DangerRow({ title, description, children }: { title: string; description: React.ReactNode; children: React.ReactNode }) {
  return (
    <div className="flex flex-wrap items-center gap-4 p-4">
      <div className="flex min-w-0 flex-1 basis-52 flex-col gap-0.5">
        <p className="text-sm font-medium">{title}</p>
        <p className="text-sm text-muted-foreground">{description}</p>
      </div>
      {children}
    </div>
  )
}

/** The chip that opens a Danger zone confirmation. */
export const dangerChip = "bg-background text-destructive hover:bg-background/70 dark:bg-white/10 dark:hover:bg-white/15"
