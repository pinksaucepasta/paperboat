"use client"

import { useRouter } from "next/navigation"
import { Button } from "@/components/ui/button"
import { Skeleton } from "@/components/ui/skeleton"
import { ErrorBlock } from "@/components/error-block"
import { pageSize, type CursorList } from "@/lib/paging"
import { cn } from "@/lib/utils"

/** `className` goes on the header and every cell (hiding on phones, alignment, widths). */
export type Column<R> = { header: string; cell: (row: R) => React.ReactNode; className?: string }

type Page = { total?: number; total_capped?: boolean; next_after?: string; next_cursor?: string; next?: string; pagination?: { total: number; next_offset: number | null } }

/** "51–100 of N" with Previous/Next; N is the server's total (100000+ when it stopped counting). */
export function PagerBar({ page, count, total, capped, hasNext, go }: { page: number; count: number; total?: number; capped?: boolean; hasNext: boolean; go: (page: number) => void }) {
  if (page === 1 && !hasNext) return total !== undefined && count > 0 ? <p className="py-3 text-right text-sm text-muted-foreground tabular-nums" data-list-range>{total} total</p> : null
  const from = (page - 1) * pageSize
  const range = `${from + 1}–${from + count}`
  return (
    <nav className="flex items-center justify-end gap-3 py-3 text-sm text-muted-foreground" aria-label="Pages">
      <span className="tabular-nums" data-list-range>
        {range}
        {total !== undefined && ` of ${total}${capped ? "+" : ""}`}
      </span>
      <Button variant="outline" size="sm" disabled={page === 1} onClick={() => go(page - 1)}>
        Previous
      </Button>
      <Button variant="outline" size="sm" disabled={!hasNext} onClick={() => go(page + 1)}>
        Next
      </Button>
    </nav>
  )
}

/**
 * The one table: column headers, faint row dividers, placeholder rows while loading, one muted line when empty.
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
      <div className="overflow-x-auto">
        <table className="w-full border-collapse text-sm">
          <thead>
            <tr className="border-b border-divider text-left text-xs text-muted-foreground">
              {columns.map((c) => (
                <th key={c.header} scope="col" className={cn("h-9 px-3 font-normal whitespace-nowrap first:pl-0 last:pr-0", c.className)}>
                  {c.header}
                </th>
              ))}
            </tr>
          </thead>
          <tbody className="divide-y divide-divider">
            {!items
              ? Array.from({ length: 8 }, (_, i) => (
                  <tr key={i} className="[&>td]:h-14 [&>td]:px-3 [&>td]:first:pl-0 [&>td]:last:pr-0">
                    {columns.map((c) => (
                      <td key={c.header} className={c.className}>
                        <Skeleton className="h-3 w-24 max-w-full" />
                      </td>
                    ))}
                  </tr>
                ))
              : items.map((row) => {
                  const href = rowHref?.(row)
                  return (
                    <tr key={rowKey(row)} {...rowProps?.(row)} onClick={href ? (event) => open(event, href) : undefined} className={cn("hover:bg-muted/40 [&>td]:h-14 [&>td]:px-3 [&>td]:py-2 [&>td]:first:pl-0 [&>td]:last:pr-0", href && "cursor-pointer")}>
                      {columns.map((c) => (
                        <td key={c.header} className={cn("max-w-[24rem] truncate", c.className)}>
                          {c.cell(row)}
                        </td>
                      ))}
                    </tr>
                  )
                })}
          </tbody>
        </table>
      </div>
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
        <PagerBar page={list.page} count={items.length} total={list.data.total ?? list.data.pagination?.total} capped={list.data.total_capped} hasNext={list.hasNext} go={list.go} />
      )}
    </Table>
  )
}
