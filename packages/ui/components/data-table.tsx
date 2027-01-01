"use client"

import { cn } from "cn"
import Link from "next/link"
import { HoverTip } from "@/components/hover-tip"
import { ListBody, ListCell, ListHead, ListHeadCell, ListRow, ListTable } from "@/components/list-table"
import { useRowActions, type RowAction } from "@/components/row-menu"
import { RowMenus } from "@/components/row-menus"
import { ShellRowCount } from "@/components/shell-scripts"
import { StatusDot, WithDot } from "@/components/status-dot"
import { Skeleton } from "@/components/ui/skeleton"
import { useLastCount } from "@/lib/last-count"
import { TextSkeleton } from "@/components/skeletons"

/**
 * What stands in for a cell while it loads: a bar of width `bar` on the 20 px line (`dot` adds a status dot after it), an
 * optional smaller `second` line, a meter's empty track (`track`), or nothing (`empty`).
 */
type Placeholder = { bar?: string; second?: string | string[]; dot?: boolean; track?: boolean; empty?: boolean }

/** `false`: not shown. */
export type Column<R> =
  | false
  | (Placeholder & {
      header: string
      /** An explanation beside the header (`InfoTip`). */
      info?: React.ReactNode
      /** What the header shows instead of its name; null shows nothing, and the name is its label. */
      head?: React.ReactNode
      cell: (row: R) => React.ReactNode
      /** What the cell of the row with this number shows while it loads, when that is more than the bar and its lines. */
      loading?: (row: number) => React.ReactNode
      /** On the header and every cell (width, hiding on phones, alignment). */
      className?: string
      /** On the cells only. They are muted, except the first column's, and cut to one line unless they set `whitespace-normal`. */
      cellClassName?: string
    })

type RowProps = React.ComponentProps<typeof ListRow> & { [data: `data-${string}`]: unknown }

type RowsProps<R> = {
  /** Undefined while loading. */
  items: R[] | undefined
  /** The first one is the record's name (`Name`). */
  columns: Column<R>[]
  rowKey: (row: R) => string
  /** The row's "…" menu, also on a right-click. */
  actions?: (row: R) => RowAction[]
  /** The same for a menu with state of its own: a component that wraps the row in `RowMenus`. `draw()` is a row without one. */
  menu?: false | ((row: R, draw: (menu?: React.ReactNode) => React.ReactElement) => React.ReactElement)
  /** Attributes of a row: `data-*`, `still`. */
  rowProps?: (row: R) => RowProps
  /** Placeholder rows while loading: as many as the list had last time, and this many before anything is known of it. */
  placeholders?: number
  /** The key the caller itself keeps the count under (`placeholders` is that count then), for server-made HTML (ShellRowCount). */
  countKey?: string
  /** A line under the last row too. */
  lastLine?: boolean
}

type TableProps<R> = RowsProps<R> & {
  /** One muted line when there is no row; without it the page says so itself. */
  empty?: string
  /** The "…" column's width, when a row has more than that button. */
  menuClassName?: string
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
  const hover = typeof title === "string" ? title : undefined
  return (
    <div className="min-w-0">
      <div className="flex h-5 min-w-0 items-center gap-2">
        <WithDot
          capitals
          dot={
            state && (
              <HoverTip
                label={state.label}
                content={<StatusDot online={Boolean(state.ok)} warn={state.warn} bad={state.bad} />}
              />
            )
          }
        >
          {href ? (
            <Link href={href} title={hover} className={cn(name, whole)}>
              {title}
            </Link>
          ) : onOpen ? (
            <button type="button" title={hover} onClick={onOpen} className={cn(name, whole)}>
              {title}
            </button>
          ) : (
            <span title={hover} className={name}>
              {title}
            </span>
          )}
        </WithDot>
        {mark}
      </div>
    </div>
  )
}

const shownOf = <R,>(columns: Column<R>[]) => columns.filter((column) => column !== false)

/** The header row of `columns`. */
export function Head<R>({
  columns,
  menu,
  menuClassName,
}: {
  columns: Column<R>[]
  menu: boolean
  menuClassName?: string
}) {
  return (
    <ListHead>
      {shownOf(columns).map(({ header, head, info, className }) => (
        <ListHeadCell key={header} className={className} aria-label={head === null ? header : undefined}>
          {head !== undefined ? (
            head
          ) : info ? (
            <span className="inline-flex items-center gap-1">
              <span className="trim-cap">{header}</span>
              {info}
            </span>
          ) : (
            header
          )}
        </ListHeadCell>
      ))}
      {menu && <ListHeadCell className={cn("w-12", menuClassName)} aria-label="Actions" />}
    </ListHead>
  )
}

function ActionsRow({ actions, draw }: { actions: RowAction[]; draw: (menu?: React.ReactNode) => React.ReactElement }) {
  const { entries, dialogs } = useRowActions(actions)
  return entries.length > 0 ? <RowMenus label="Actions" entries={entries} dialogs={dialogs} row={draw} /> : draw()
}

function Row<R>({ row, columns, actions, menu, rowProps }: { row: R } & Omit<RowsProps<R>, "items" | "rowKey">) {
  const draw = (button?: React.ReactNode) => (
    <ListRow {...rowProps?.(row)}>
      {shownOf(columns).map((c, index) => {
        const content = c.cell(row)
        return (
          <ListCell
            key={c.header}
            // Cut text is whole on hover; a cell of elements titles its own.
            title={typeof content === "string" ? content : undefined}
            className={cn(
              !c.cellClassName?.includes("whitespace-normal") && "truncate",
              index > 0 && "text-muted-foreground",
              c.className,
              c.cellClassName,
            )}
          >
            {content}
          </ListCell>
        )
      })}
      {(actions || menu) && <ListCell className="text-right">{button}</ListCell>}
    </ListRow>
  )
  if (menu) return menu(row, draw)
  return actions ? <ActionsRow actions={actions(row)} draw={draw} /> : draw()
}

/** Rows while they load: a cell per column with its header's classes, so nothing moves when the data lands. */
function PlaceholderRows<R>({ rows, columns, menu }: { rows: number; columns: Column<R>[]; menu: boolean }) {
  return Array.from({ length: rows }, (_, row) => (
    <ListRow key={row} still>
      {shownOf(columns).map((c, index) => {
        const end = c.className?.includes("text-right")
        return (
          <ListCell key={c.header} className={cn(c.className, c.cellClassName)}>
            {c.loading?.(row)}
            {c.track && <div className="h-1.5 rounded-full bg-muted" />}
            {!c.empty && !c.track && !c.loading && (
              <>
                <div className={cn("flex h-5 items-center gap-2", end && "justify-end")}>
                  <Skeleton className={cn("h-3 max-w-full", c.bar ?? (index ? "w-16" : "w-36"))} />
                  {c.dot && <Skeleton className="size-2 shrink-0 rounded-full" />}
                </div>
                {[c.second ?? []].flat().map((second, line) => (
                  // Where the line is only on some widths ("w-24 sm:hidden"), so is its place.
                  <TextSkeleton
                    key={line}
                    line={cn("text-xs", end && "justify-end", second.match(/\S*hidden/)?.[0])}
                    className={second}
                  />
                ))}
              </>
            )}
          </ListCell>
        )
      })}
      {menu && <ListCell />}
    </ListRow>
  ))
}

/** The key a list's row count is kept under when its caller keeps none: a page's lists are told apart by their columns. */
const countOf = <R,>(columns: Column<R>[]) =>
  `{path}:${shownOf(columns)
    .map(({ header }) => header)
    .join()}`

/** The `<tbody>` of `items`, or its placeholders. `Table` has one; a list in groups puts several in a `ListTable`. */
export function Rows<R>({ items, rowKey, placeholders = 8, countKey, lastLine, ...row }: RowsProps<R>) {
  const own = countOf(row.columns)
  const last = useLastCount(own, items?.length)
  const count = countKey ? placeholders : (last ?? placeholders)
  return (
    <ListBody lastLine={lastLine}>
      {items ? (
        items.map((item) => <Row key={rowKey(item)} row={item} {...row} />)
      ) : (
        <>
          <PlaceholderRows rows={Math.min(count, 50)} columns={row.columns} menu={Boolean(row.actions || row.menu)} />
          <ShellRowCount list={countKey ?? own} />
        </>
      )}
    </ListBody>
  )
}

/** A list from its columns: placeholder rows while loading, one muted line when empty. Other attributes go on the `<table>`. */
export function Table<R>({
  items,
  columns,
  rowKey,
  actions,
  menu,
  rowProps,
  placeholders,
  countKey,
  lastLine,
  empty,
  menuClassName,
  ...table
}: TableProps<R>) {
  // A list that was empty last time stands as its one line, not as rows.
  const none = useLastCount(countOf(columns), items?.length) === 0 && !items && !countKey
  return (
    <div data-state={!items ? "loading" : items.length === 0 ? "empty" : "ready"}>
      <ListTable {...table}>
        <Head columns={columns} menu={Boolean(actions || menu)} menuClassName={menuClassName} />
        <Rows {...{ items, columns, rowKey, actions, menu, rowProps, placeholders, countKey, lastLine }} />
      </ListTable>
      {empty !== undefined && items?.length === 0 && (
        <p className="py-12 text-center text-sm text-muted-foreground">{empty}</p>
      )}
      {empty !== undefined && none && (
        <div className="py-12">
          <TextSkeleton line="text-sm justify-center" className="w-40" />
        </div>
      )}
    </div>
  )
}
