"use client"

import Link from "next/link"
import { ErrorBlock } from "@/components/error-block"
import { HoverTip } from "@/components/hover-tip"
import { ListPager } from "@/components/list-pager"
import { ListHead, ListRow, ListTable } from "@/components/list-table"
import { useRowActions, type RowAction } from "@/components/row-menu"
import { RowMenus } from "@/components/row-menus"
import { TableRowsSkeleton } from "@/components/skeletons"
import { StatusDot } from "@/components/status-dot"
import { pageSize, type CursorList } from "@/lib/paging"
import { cn } from "@/lib/utils"

/** `className` goes on the header and every cell (hiding on phones, widths). */
export type Column<R> = { header: string; cell: (row: R) => React.ReactNode; className?: string }

type Page = {
  next_after?: string
  next_cursor?: string
  total?: number
  total_capped?: boolean
  pagination?: { total: number }
}

type TableProps<R> = {
  /** Undefined while loading. */
  items: R[] | undefined
  /** The first one is the record's name (`Name`). */
  columns: Column<R>[]
  rowKey: (row: R) => string
  /** The row's "…" menu, also on a right-click. */
  actions?: (row: R) => RowAction[]
  empty: string
  /** Placeholder rows while loading. */
  placeholders?: number
}

/** A record's state: a dot behind its name, the word in the dot's tooltip. Grey unless `ok`, `warn` or `bad`. */
export type State = { label: string; ok?: boolean; warn?: boolean; bad?: boolean }

/** The first column of every list: the record's name, on one line, which opens it from anywhere on the row. */
export function Name({
  href,
  onOpen,
  title,
  state,
  mark,
}: {
  /** Its page, or what the row opens in place. */
  href?: string
  onOpen?: () => void
  title: React.ReactNode
  state?: State
  mark?: React.ReactNode
}) {
  const name = "min-w-0 truncate-x trim-cap text-left font-medium"
  const whole = "outline-none after:absolute after:inset-0 focus-visible:after:ring-2 focus-visible:after:ring-ring/30"
  return (
    <div className="min-w-0">
      <div className="flex h-5 min-w-0 items-center gap-2">
        {href ? (
          <Link href={href} className={cn(name, whole)}>
            {title}
          </Link>
        ) : onOpen ? (
          <button type="button" onClick={onOpen} className={cn(name, whole)}>
            {title}
          </button>
        ) : (
          <span className={name}>{title}</span>
        )}
        {state && (
          <HoverTip
            label={state.label}
            content={<StatusDot online={Boolean(state.ok)} warn={state.warn} bad={state.bad} letters="mixed" />}
          />
        )}
        {mark}
      </div>
    </div>
  )
}

function Row<R>({ row, columns, actions }: { row: R; columns: Column<R>[]; actions?: (row: R) => RowAction[] }) {
  const { entries, dialogs } = useRowActions(actions?.(row) ?? [])
  const draw = (menu?: React.ReactNode) => (
    <ListRow>
      {columns.map((c, index) => (
        <td key={c.header} className={cn("truncate", index > 0 && "text-muted-foreground", c.className)}>
          {c.cell(row)}
        </td>
      ))}
      {actions && <td className="text-right">{menu}</td>}
    </ListRow>
  )
  return entries.length > 0 ? <RowMenus label="Actions" entries={entries} dialogs={dialogs} row={draw} /> : draw()
}

/** A list from its columns: placeholder rows while loading, one muted line when empty. */
export function Table<R>({ items, columns, rowKey, actions, empty, placeholders = 8 }: TableProps<R>) {
  return (
    <div data-state={!items ? "loading" : items.length === 0 ? "empty" : "ready"}>
      <ListTable>
        <ListHead>
          {columns.map((c) => (
            <th key={c.header} className={c.className}>
              {c.header}
            </th>
          ))}
          {actions && <th className="w-12" aria-label="Actions" />}
        </ListHead>
        <tbody className="divide-y divide-divider">
          {items ? (
            items.map((row) => <Row key={rowKey(row)} row={row} columns={columns} actions={actions} />)
          ) : (
            <TableRowsSkeleton
              rows={placeholders}
              columns={[
                ...columns.map((c, index) =>
                  index ? { className: c.className, bar: "w-16" } : { className: c.className, bar: "w-36" },
                ),
                actions && ({ empty: true } as const),
              ].map((c) => c ?? false)}
            />
          )}
        </tbody>
      </ListTable>
      {items?.length === 0 && <p className="py-12 text-center text-sm text-muted-foreground">{empty}</p>}
    </div>
  )
}

/** A server-paged list with every state: loading, an error with Retry, empty, and its pages. */
export function DataTable<P extends Page, R>({
  what,
  list,
  rows,
  ...table
}: { what: string; list: CursorList<P>; rows: (data: P) => R[] } & Omit<TableProps<R>, "items">) {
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
