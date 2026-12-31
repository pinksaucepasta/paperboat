"use client"

import { ClockCounterClockwiseIcon, CopyIcon } from "@phosphor-icons/react"
import type { InfiniteData, UseInfiniteQueryResult } from "@tanstack/react-query"
import { LoadError } from "@/components/load-error"
import { Button } from "@/components/button"
import { copyWithToast } from "@/lib/clipboard"
import { ListOrEmpty } from "@/components/list-or-empty"
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/sheet"
import { Table, type Column } from "@/components/data-table"

export type LogQuery<Page> = UseInfiniteQueryResult<InfiniteData<Page, unknown>>

/**
 * The table both logs use: header, loading rows shaped like the loaded ones, the empty and error
 * states, and "Load more" for the next cursor page.
 */
export function LogTable<Page, Row extends { id: string }>({
  query,
  columns,
  items,
  what,
  empty,
  filtered,
}: {
  query: LogQuery<Page>
  columns: Column<Row>[]
  /** Rows loaded so far. */
  items: Row[]
  /** "activity", "connections": for the error line. */
  what: string
  empty: { title: string; description: string; info?: React.ReactNode }
  /** A filter is on: no rows is a muted line, not the empty state. */
  filtered: boolean
}) {
  if (query.isError && !query.data) return <LoadError what={what} error={query.error} retry={() => query.refetch()} />
  const none = (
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
    <ListOrEmpty isEmpty={filtered ? false : query.isSuccess ? !items.length : undefined} empty={none}>
      <div className="flex flex-col">
        <Table
          lastLine
          items={query.isPending ? undefined : items}
          columns={columns}
          rowKey={(row) => row.id}
          rowProps={(row) => ({ "data-log-row": row.id })}
          empty="Nothing matches these filters"
          placeholders={15}
        />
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
    </ListOrEmpty>
  )
}

/** The fields that say why, read whole; every other value is one line. */
const sentences = ["Result", "Reason"]

/** A row's details, from the right: every field as label and value, then the row's actions. */
export function LogDrawer({
  open,
  onOpenChange,
  rowId,
  title,
  fields,
  json,
  children,
}: {
  open: boolean
  /** The row the drawer belongs to (its data-log-row): focus goes back to its button on close. */
  onOpenChange: (open: boolean) => void
  rowId: string
  title: string
  fields: [label: string, value: React.ReactNode][]
  /** What the row is made from, to copy. */
  json?: object
  /** Actions, under the fields. */
  children: React.ReactNode
}) {
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent
        className="gap-0 overflow-y-auto text-sm data-[side=right]:w-full sm:max-w-md"
        data-log-drawer
        finalFocus={() =>
          document.querySelector<HTMLElement>(`[data-log-row="${CSS.escape(rowId)}"] button`) ?? undefined
        }
      >
        <SheetHeader>
          {/* The whole event, on as many lines as it takes. */}
          <SheetTitle className="min-h-8 pr-6 text-base wrap-anywhere whitespace-normal!" data-sentence>
            {title}
          </SheetTitle>
        </SheetHeader>
        <dl className="grid grid-cols-[minmax(0,6.5rem)_minmax(0,1fr)] gap-x-4 px-6 sm:grid-cols-[minmax(0,8rem)_minmax(0,1fr)]">
          {fields
            .filter(([, value]) => value !== undefined && value !== null && value !== "" && value !== false)
            .map(([label, value]) => (
              <div key={label} className="col-span-2 grid grid-cols-subgrid border-b border-divider py-2">
                <dt className="text-muted-foreground">{label}</dt>
                {sentences.includes(label) ? (
                  <dd className="min-w-0 break-words" data-sentence>
                    {value}
                  </dd>
                ) : (
                  <dd className="min-w-0 truncate" title={typeof value === "string" ? value : undefined}>
                    {value}
                  </dd>
                )}
              </div>
            ))}
        </dl>
        <div className="flex flex-wrap gap-2 p-6 *:grow">
          {children}
          {json && (
            <Button variant="outline" onClick={() => void copyWithToast(JSON.stringify(json, null, 2), "JSON")}>
              <CopyIcon data-icon="inline-start" />
              Copy JSON
            </Button>
          )}
        </div>
      </SheetContent>
    </Sheet>
  )
}
