"use client"

import { CheckIcon } from "@phosphor-icons/react"
import { Children } from "react"
import { TextSkeleton } from "@/components/skeletons"
import { FieldTitle } from "@/components/ui/field"
import { Skeleton } from "@/components/ui/skeleton"
import { useCount } from "@/lib/last-count"
import { cn } from "@/lib/utils"

/**
 * What was found, as rows that fill in the form: a title, a control on its right, and the rows in a box that scrolls.
 * With no rows, `note` says why in one line.
 */
export function PickList({
  title,
  action,
  loading,
  note,
  children,
}: {
  title: string
  action?: React.ReactNode
  loading?: boolean
  note?: React.ReactNode
  children?: React.ReactNode
}) {
  // As many rows as this list had the last time, or its one note.
  const rows = useCount(`pick-${title}`, loading ? undefined : note ? 0 : Children.count(children), 3)
  return (
    <div role="group" aria-label={title} className="flex flex-col gap-1.5">
      <div className="flex min-h-7 items-center justify-between gap-2">
        <FieldTitle className="min-w-0 truncate">{title}</FieldTitle>
        {action}
      </div>
      {(loading ? rows > 0 : !note) ? (
        <ul className="max-h-44 divide-y divide-divider overflow-y-auto rounded-md border border-input">
          {loading
            ? Array.from({ length: Math.min(rows, 5) }, (_, row) => (
                <li key={row} className="flex h-9 items-center justify-between px-2.5">
                  <Skeleton className="h-3 w-28" />
                  <Skeleton className="h-3 w-20" />
                </li>
              ))
            : children}
        </ul>
      ) : (
        <p role="status" className="rounded-md border border-dashed border-input px-2.5 py-2 text-muted-foreground">
          {loading ? <TextSkeleton line="" className="w-56" /> : note}
        </p>
      )}
    </div>
  )
}

/** One row. `done` (what it is published as) takes the place of choosing it. */
export function PickRow({
  name,
  detail,
  aside,
  chosen,
  done,
  onPick,
}: {
  name: string
  detail?: string
  aside?: string
  chosen: boolean
  done?: React.ReactNode
  onPick: () => void
}) {
  const text = (
    <span className="flex min-w-0 flex-1 items-baseline gap-2">
      <span className="truncate">{name}</span>
      {detail && <span className="min-w-0 flex-1 basis-0 truncate text-muted-foreground">{detail}</span>}
    </span>
  )
  if (done)
    return (
      <li className="flex h-9 items-center gap-3 px-2.5 text-muted-foreground">
        {text}
        <span className="flex shrink-0 items-center gap-1.5">Published {done}</span>
      </li>
    )
  return (
    <li>
      <button
        type="button"
        aria-pressed={chosen}
        onClick={onPick}
        className="flex h-9 w-full items-center gap-3 px-2.5 text-left outline-none hover:bg-accent focus-visible:ring-2 focus-visible:ring-ring/30 focus-visible:ring-inset aria-pressed:bg-accent"
      >
        {text}
        {/* The tick's room is always there, so the addresses stay in one column. */}
        <span className="flex shrink-0 items-center gap-1.5 font-mono text-muted-foreground">
          {aside}
          <CheckIcon weight="bold" className={cn("size-3.5 text-primary", !chosen && "invisible")} />
        </span>
      </button>
    </li>
  )
}
