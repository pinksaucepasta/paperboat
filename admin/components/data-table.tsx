"use client"

import { useRouter } from "next/navigation"
import { ErrorBlock } from "@/components/error-block"
import { ListPager } from "@/components/list-pager"
import { ListHead, ListRow, ListTable } from "@/components/list-table"
import { TableRowsSkeleton } from "@/components/skeletons"
import { pageSize, type CursorList } from "@/lib/paging"
import { cn } from "@/lib/utils"

/** `className` goes on the header and every cell (hiding on phones, alignment, widths). */
export type Column<R> = { header: string; cell: (row: R) => React.ReactNode; className?: string }

type Page = { total?: number; total_capped?: boolean; next_after?: string; next_cursor?: string; next?: string; pagination?: { total: number; next_offset: number | null } }

/**
 * A list from its columns: placeholder rows while loading, one muted line when empty.
 * With `rowHref` the whole row opens the record (its first cell still holds a real link, for the keyboard).
 */
export function Table<R>({
  what,
  items,
  columns,
  rowKey,
  empty,
  rowHref,
  rowProps,
  children,
}: {
  what: string
  /** undefined while loading. */
  items: R[] | undefined
  columns: Column<R>[]
  rowKey: (row: R) => string
  empty: string
  rowHref?: (row: R) => string | undefined
  rowProps?: (row: R) => Record<`data-${string}`, string | number | boolean>
  /** The pager. */
  children?: React.ReactNode
}) {
  const router = useRouter()
  const open = (event: React.MouseEvent<HTMLTableRowElement>, href: string) => {
    const target = event.target as Element
    // A dialog opened from the row is a portal: its clicks reach here through React but are not inside the row.
    if (!event.currentTarget.contains(target) || target.closest("a,button,input,label") || window.getSelection()?.toString()) return
    if (event.metaKey || event.ctrlKey) window.open(href, "_blank", "noopener")
    else router.push(href)
  }
  return (
    <div data-table={what} data-state={!items ? "loading" : items.length === 0 ? "empty" : "ready"}>
      <ListTable>
        <ListHead>
          {columns.map((c) => (
            <th key={c.header} scope="col" className={c.className}>
              {c.header}
            </th>
          ))}
        </ListHead>
        <tbody className="divide-y divide-divider">
          {!items ? (
            <TableRowsSkeleton rows={8} columns={columns.map((c) => ({ className: c.className }))} />
          ) : (
            items.map((row) => {
              const href = rowHref?.(row)
              return (
                <ListRow key={rowKey(row)} {...rowProps?.(row)} onClick={href ? (event) => open(event, href) : undefined} className={cn(href && "cursor-pointer")}>
                  {columns.map((c) => (
                    <td key={c.header} className={cn("truncate", c.className)}>
                      {c.cell(row)}
                    </td>
                  ))}
                </ListRow>
              )
            })
          )}
        </tbody>
      </ListTable>
      {items?.length === 0 && <p className="py-12 text-center text-sm text-muted-foreground">{empty}</p>}
      {children}
    </div>
  )
}

/**
 * A server-paged table with every state: loading (rows shaped like the loaded ones), error (message, reference,
 * Retry), empty, and data with the pager. `rows` picks the page's items out of the response.
 */
export function DataTable<P extends Page, R>({
  list,
  rows,
  ...table
}: {
  list: CursorList<P>
  rows: (data: P) => R[]
} & Omit<React.ComponentProps<typeof Table<R>>, "items">) {
  if (list.isError) return <ErrorBlock what={table.what} error={list.error} retry={() => list.refetch()} />
  const items = list.data ? rows(list.data) : undefined
  return (
    <Table {...table} items={items}>
      {list.data && items && (
        <ListPager page={list.page} size={pageSize} count={items.length} total={list.data.total ?? list.data.pagination?.total} capped={list.data.total_capped} more={list.hasNext} go={list.go} />
      )}
    </Table>
  )
}
