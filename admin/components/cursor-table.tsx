"use client"

import { Table } from "@/components/data-table"
import { ErrorBlock } from "@/components/error-block"
import { ListPager } from "@/components/list-pager"
import { pageSize, type CursorList } from "@/lib/paging"

type Page = {
  next_after?: string
  next_cursor?: string
  total?: number
  total_capped?: boolean
  pagination?: { total: number }
}

/** The shared Table over one of the panel's server-paged lists: loading, an error with Retry, empty, and its pages. */
export function CursorTable<P extends Page, R>({
  what,
  list,
  rows,
  ...table
}: { what: string; list: CursorList<P>; rows: (data: P) => R[] } & Omit<
  React.ComponentProps<typeof Table<R>>,
  "items"
>) {
  if (list.isError && !list.data) return <ErrorBlock what={what} error={list.error} retry={() => list.refetch()} />
  const items = list.data && rows(list.data)
  return (
    <div data-list={what}>
      <Table {...table} items={items} />
      {list.data && items && (
        <ListPager
          page={list.page}
          size={pageSize}
          count={items.length}
          total={list.data.total ?? list.data.pagination?.total}
          capped={list.data.total_capped}
          more={list.hasNext}
          go={list.go}
        />
      )}
    </div>
  )
}
