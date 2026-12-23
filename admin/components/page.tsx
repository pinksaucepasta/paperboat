import Link from "next/link"
import { CommandSearch } from "@/components/command-search"
import { Detail } from "@/components/detail"
import { Crumb, CrumbLink, HeaderBar } from "@/components/header-bar"
import { InfoTip } from "@/components/info-tip"
import { PageMain, PageTitle } from "@/components/page-main"
import { PageTabs, tabPanelProps } from "@/components/page-tabs"
import { SectionHeading } from "@/components/section"
import { cn } from "@/lib/utils"

/** A page: its crumbs and search, and the one content column. An object's page passes `parent` and shows its name as `ObjectTitle`. */
export function Page({ title, parent, children }: { title: React.ReactNode; parent?: { href: string; title: string }; children: React.ReactNode }) {
  return (
    <>
      <HeaderBar actions={<CommandSearch />}>
        {parent && <CrumbLink href={parent.href}>{parent.title}</CrumbLink>}
        <Crumb>{title}</Crumb>
      </HeaderBar>
      <PageMain className="flex flex-col gap-8">{children}</PageMain>
    </>
  )
}

/** An object's name at the top of its page, with a line of facts. */
export function ObjectTitle({ children, detail }: { children: React.ReactNode; detail?: React.ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <PageTitle>{children}</PageTitle>
      {detail && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-muted-foreground">{detail}</div>}
    </div>
  )
}

/** A tab bar and what it switches. */
export function Tabbed<Id extends string>({ label, tabs, value, onChange, children }: { label: string; tabs: readonly (readonly [Id, string])[]; value: Id; onChange: (id: Id) => void; children: React.ReactNode }) {
  return (
    <div className="flex flex-col gap-6">
      <PageTabs label={label} tabs={tabs.map(([id, title]) => ({ id, title }))} value={value} onChange={onChange} />
      <div {...tabPanelProps(value)} className="flex min-w-0 flex-col gap-6">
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

/** Label–value rows for one record, two columns on wide screens (the console's Details). */
export function Facts({ rows }: { rows: [string, React.ReactNode][] }) {
  return (
    <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
      {rows.map(([label, value]) => (
        <Detail key={label} label={label} control>
          {value}
        </Detail>
      ))}
    </dl>
  )
}

/** A figure panel, like the console's usage stats; with `href` it opens the list behind the figure. */
export function Stat({ label, value, note, info, href }: { label: string; value: React.ReactNode; note?: React.ReactNode; info?: React.ReactNode; href?: string }) {
  return (
    <div className={cn("surface-pattern relative flex min-w-0 flex-col gap-2 p-4 md:p-5", href && "hover:ring-1 hover:ring-ring/30")} data-stat={label}>
      <span className="flex items-center gap-1 text-xs font-medium text-muted-foreground">
        {href ? (
          // The stretched ::after makes the whole panel the link, while its name stays the label.
          <Link href={href} className="rounded-sm outline-none after:absolute after:inset-0 after:rounded-lg focus-visible:after:ring-2 focus-visible:after:ring-ring/50">
            {label}
          </Link>
        ) : (
          label
        )}
        {info && (
          <span className="relative z-10 inline-flex">
            <InfoTip label={`About ${label.toLowerCase()}`}>{info}</InfoTip>
          </span>
        )}
      </span>
      <span className="font-heading text-2xl font-semibold tracking-tight break-words tabular-nums">{value}</span>
      {note && <span className="text-xs text-muted-foreground">{note}</span>}
    </div>
  )
}

/** The console's Danger zone with one row per action, each with a light chip opening its confirmation. */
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
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <p className="text-sm font-medium">{title}</p>
        <p className="text-sm text-muted-foreground">{description}</p>
      </div>
      {children}
    </div>
  )
}

/** The chip that opens a Danger zone confirmation. */
export const dangerChip = "bg-background text-destructive hover:bg-background/70 dark:bg-white/10 dark:hover:bg-white/15"
