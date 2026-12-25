import { cn } from "cn"

import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"

/**
 * shadcn's table as every list draws it: no outer box, fixed column widths, faint dividers (DESIGN.md, Lists and menus).
 * Its container does not scroll or clip: the columns always fit, and focus rings and sticky parts reach outside.
 */
export function ListTable({ className, ...props }: React.ComponentProps<"table">) {
  return (
    <div className="*:data-[slot=table-container]:overflow-visible">
      <Table className={cn("table-fixed text-sm", className)} {...props} />
    </div>
  )
}

/** Its header row; the children are `ListHeadCell`s. */
export function ListHead({ children }: { children: React.ReactNode }) {
  return (
    <TableHeader className="text-xs">
      <TableRow className="border-divider hover:bg-transparent has-aria-expanded:bg-transparent">{children}</TableRow>
    </TableHeader>
  )
}

export function ListHeadCell({ className, ...props }: React.ComponentProps<"th">) {
  return (
    <TableHead
      className={cn(
        "h-9 px-3 font-normal whitespace-normal text-muted-foreground [&:has([role=checkbox])]:pr-3",
        className,
      )}
      {...props}
    />
  )
}

/** Its rows. `lastLine` also draws the line under the last one. */
export function ListBody({ lastLine, ...props }: React.ComponentProps<"tbody"> & { lastLine?: boolean }) {
  return <TableBody className={lastLine ? "border-b border-divider" : undefined} {...props} />
}

/**
 * One of its rows; `still` when nothing opens from it, so it does not light up under the pointer.
 * A link inside with `after:absolute after:inset-0` makes the whole row open its record.
 */
export function ListRow({ still, className, ...props }: React.ComponentProps<"tr"> & { still?: boolean }) {
  return (
    <TableRow
      className={cn(
        "group relative border-divider has-aria-expanded:bg-transparent",
        still
          ? "hover:bg-transparent"
          : "hover:bg-surface hover:has-aria-expanded:bg-surface data-popup-open:bg-surface",
        className,
      )}
      {...props}
    />
  )
}

export function ListCell({ className, ...props }: React.ComponentProps<"td">) {
  return (
    <TableCell
      className={cn(
        "h-14 px-3 py-0 [&:has([role=checkbox])]:pr-3",
        // `truncate` needs shadcn's nowrap; any other cell may wrap.
        !/\btruncate\b/.test(className ?? "") && "whitespace-normal",
        className,
      )}
      {...props}
    />
  )
}
