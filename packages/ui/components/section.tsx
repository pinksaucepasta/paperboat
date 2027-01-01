"use client"

import { useEffect, useRef } from "react"
import { Button } from "@/components/button"
import { InfoTip } from "@/components/info-tip"
import { Label } from "@/components/label"
import { cn } from "@/lib/utils"

type Heading = {
  title: string
  /** The title's element id, for a control that is labelled by it. */
  id?: string
  /** An ⓘ next to the title explaining the section, with its own short heading. */
  info?: { title: string; body: React.ReactNode }
  /** A control on the right of the title, such as "Add". */
  action?: React.ReactNode
}

/**
 * A section's title row (32 px, the title on its cap height, an optional ⓘ and action). The title in lower case with
 * dashes is its anchor (`/account#file-transfers`), which search links to (lib/settings-index.ts). Section uses
 * it; a section whose body is a table, a panel or cards uses it alone over that body.
 */
export function SectionHeading({ title, id, info, action, className }: Heading & { className?: string }) {
  const anchor = title.toLowerCase().replace(/[^a-z0-9]+/g, "-")
  const row = useRef<HTMLDivElement>(null)
  // A section drawn after its page (its data had to load) is reached here: the browser looked for the hash too early.
  useEffect(() => {
    if (window.location.hash === `#${anchor}`) row.current?.scrollIntoView()
  }, [anchor])
  return (
    <div ref={row} id={anchor} className="flex min-h-8 scroll-mt-20 flex-wrap items-center gap-x-1.5 gap-y-3">
      <h2 id={id} className={cn("flex min-w-0 items-center gap-1.5 text-sm font-medium", className)}>
        <span className="truncate-x trim-cap" title={title}>
          {title}
        </span>
        {info && (
          <InfoTip label={`About ${title.toLowerCase()}`}>
            <span className="font-medium">{info.title}</span>
            <span className="text-muted-foreground">{info.body}</span>
          </InfoTip>
        )}
      </h2>
      {/* `data-full` asks for a row of its own on a phone. */}
      {action && <div className="ml-auto max-sm:has-data-full:w-full">{action}</div>}
    </div>
  )
}

/** A titled page section (Account, a tunnel's hostnames, Network…), its rows divided below the title. */
export function Section({ children, ...heading }: Heading & { children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3">
      <SectionHeading {...heading} />
      <div className="flex flex-col border-t border-divider">{children}</div>
    </section>
  )
}

/** The end of an object's page (DESIGN.md, Destructive actions): a faint red panel, one row for each thing that goes. */
export function DangerZone({ children }: { children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-3" data-danger-zone>
      <SectionHeading title="Danger zone" className="text-destructive" />
      <div className="flex flex-col divide-y divide-destructive/10 rounded-lg bg-destructive/5 dark:bg-destructive/10">
        {children}
      </div>
    </section>
  )
}

/** A light chip with red text, on a faint red ground: what opens a confirmation. */
export const dangerChip =
  "bg-background text-destructive hover:bg-background/70 dark:bg-white/10 dark:hover:bg-white/15"

/** What goes, and a light chip with red text that opens the confirmation. */
export function DangerRow({
  title,
  description,
  action,
  disabled,
  onAction,
}: {
  title: string
  description: React.ReactNode
  action: string
  disabled?: boolean
  onAction: () => void
}) {
  return (
    <div className="flex flex-wrap items-center gap-4 p-4">
      <div className="flex min-w-0 flex-1 basis-52 flex-col gap-0.5">
        <p className="text-sm font-medium">{title}</p>
        <p className="text-sm text-muted-foreground">{description}</p>
      </div>
      <Button variant="secondary" size="lg" className={dangerChip} disabled={disabled} onClick={onAction}>
        {action}
      </Button>
    </div>
  )
}

export function Row({
  label,
  tip,
  htmlFor,
  children,
}: {
  label: React.ReactNode
  tip?: React.ReactNode
  htmlFor?: string
  children: React.ReactNode
}) {
  return (
    <div className="flex min-h-11 items-center justify-between gap-6 border-b border-divider py-1 text-sm">
      {tip ? (
        <div className="flex items-center gap-1.5">
          <Label htmlFor={htmlFor} className="block text-muted-foreground">
            {label}
          </Label>
          {tip}
        </div>
      ) : (
        <Label htmlFor={htmlFor} className="block text-muted-foreground">
          {label}
        </Label>
      )}
      <div className="min-w-0 truncate text-right">{children}</div>
    </div>
  )
}

/** A setting inside a Section: label, a muted line under it, and its control (a switch) on the right. */
export function SettingRow({
  label,
  description,
  htmlFor,
  stack,
  children,
}: {
  label: React.ReactNode
  description?: React.ReactNode
  htmlFor?: string
  /** On a phone the control goes under the text, full width: for a wide one beside a long sentence. */
  stack?: boolean
  children: React.ReactNode
}) {
  return (
    <div
      className={`flex items-center justify-between gap-6 border-b border-divider py-3 text-sm ${stack ? "max-sm:flex-col max-sm:items-stretch max-sm:gap-2" : ""}`}
    >
      <div className="flex min-w-0 flex-col gap-0.5">
        <Label htmlFor={htmlFor} className="block">
          {label}
        </Label>
        {/* a div: descriptions can hold a Skeleton (a div), which a <p> would split during server HTML parsing */}
        {description && <div className="text-muted-foreground">{description}</div>}
      </div>
      {/* A 32 px control takes 28 px of the row, so a row with one is as high as a row of two lines of text. */}
      <div className="-my-0.5 shrink-0">{children}</div>
    </div>
  )
}
