"use client"

import { ClockCounterClockwiseIcon } from "@phosphor-icons/react"
import type { InfiniteData, UseInfiniteQueryResult } from "@tanstack/react-query"
import { TableRowsSkeleton, type SkeletonColumn } from "@/components/skeletons"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/ui/button"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet"

export type LogQuery<Page> = UseInfiniteQueryResult<InfiniteData<Page, unknown>>

/** A column: its header text and the classes its header, cells and loading cell share. */
export type LogColumn = { title: string; className?: string; bar?: string; info?: React.ReactNode } | false

/**
 * The table both logs use: header, loading rows shaped like the loaded ones, the empty and error
 * states, and "Load more" for the next cursor page.
 */
export function LogTable<Page>({
  query,
  columns,
  count,
  what,
  empty,
  filtered,
  children,
}: {
  query: LogQuery<Page>
  columns: LogColumn[]
  /** Rows loaded so far. */
  count: number
  /** "activity", "connections": for the error line. */
  what: string
  empty: { title: string; description: string; info?: React.ReactNode }
  /** A filter is on: no rows is a muted line, not the empty state. */
  filtered: boolean
  children: React.ReactNode
}) {
  const shown = columns.filter((column) => column !== false)
  if (query.isError && !query.data) return <LoadError what={what} error={query.error} retry={() => query.refetch()} />
  if (query.isSuccess && !count && !filtered)
    return (
      <Empty className="py-16">
        <EmptyHeader>
          <EmptyMedia variant="icon">
            <ClockCounterClockwiseIcon />
          </EmptyMedia>
          <EmptyTitle className="flex items-center gap-1.5">
            {empty.title}
            {empty.info}
          </EmptyTitle>
          <EmptyDescription>{empty.description}</EmptyDescription>
        </EmptyHeader>
      </Empty>
    )
  return (
    <div className="flex flex-col">
      <table className="w-full table-fixed text-sm">
        <thead className="border-b border-divider text-left text-xs text-muted-foreground">
          <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">
            {shown.map((column) => (
              <th key={column.title} className={column.className}>
                {column.info ? (
                  <span className="inline-flex items-center gap-1">
                    <span className="trim-cap">{column.title}</span>
                    {column.info}
                  </span>
                ) : (
                  column.title
                )}
              </th>
            ))}
          </tr>
        </thead>
        {query.isPending ? (
          <tbody>
            <TableRowsSkeleton
              rows={15}
              columns={shown.map((column): SkeletonColumn => ({ className: column.className, bar: column.bar }))}
            />
          </tbody>
        ) : (
          <tbody className="divide-y divide-divider border-b border-divider">
            {count ? (
              children
            ) : (
              <tr>
                <td colSpan={shown.length} className="py-12 text-center text-muted-foreground">
                  Nothing matches these filters
                </td>
              </tr>
            )}
          </tbody>
        )}
      </table>
      {query.hasNextPage && (
        <Button
          variant="secondary"
          className="mt-4 self-center"
          onClick={() => query.fetchNextPage()}
          disabled={query.isFetchingNextPage}
        >
          {query.isFetchingNextPage ? "Loading…" : "Load more"}
        </Button>
      )}
      {query.isFetchNextPageError && (
        <p className="mt-2 text-center text-sm text-destructive">Couldn’t load more. Try again.</p>
      )}
    </div>
  )
}

/** A row's details, from the right: every field as label and value, then the row's actions. */
export function LogDrawer({
  open,
  onOpenChange,
  rowId,
  title,
  fields,
  children,
}: {
  open: boolean
  /** The row the drawer belongs to (its data-log-row): focus goes back to its button on close. */
  onOpenChange: (open: boolean) => void
  rowId: string
  title: string
  fields: [label: string, value: React.ReactNode][]
  /** Actions, under the fields. */
  children: React.ReactNode
}) {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent
        className="gap-0 overflow-y-auto text-sm sm:max-w-md"
        data-log-drawer
        finalFocus={() =>
          document.querySelector<HTMLElement>(`[data-log-row="${CSS.escape(rowId)}"] button`) ?? undefined
        }
      >
        <SheetHeader>
          <SheetTitle className="pr-6 text-base">{title}</SheetTitle>
        </SheetHeader>
        <dl className="grid grid-cols-[minmax(0,8rem)_minmax(0,1fr)] gap-x-4 px-6">
          {fields
            .filter(([, value]) => value !== undefined && value !== null && value !== "")
            .map(([label, value]) => (
              <div key={label} className="col-span-2 grid grid-cols-subgrid border-b border-divider py-2">
                <dt className="text-muted-foreground">{label}</dt>
                <dd className="min-w-0 break-words">{value}</dd>
              </div>
            ))}
        </dl>
        <div className="flex flex-wrap gap-2 p-6">{children}</div>
      </SheetContent>
    </Sheet>
  )
}
