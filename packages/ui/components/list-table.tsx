import { cn } from "@/lib/utils"

/** The table of every list: no outer box, fixed column widths, faint dividers (DESIGN.md, Lists and menus). */
export function ListTable(props: React.ComponentProps<"table">) {
  return <table className="w-full table-fixed text-sm" {...props} />
}

/** Its header row; the children are `<th>`s. */
export function ListHead({ children }: { children: React.ReactNode }) {
  return (
    <thead className="border-b border-divider text-left text-xs text-muted-foreground">
      <tr className="[&>th]:h-9 [&>th]:px-3 [&>th]:font-normal">{children}</tr>
    </thead>
  )
}

/** One of its rows. A link inside with `after:absolute after:inset-0` makes the whole row open its record. */
export function ListRow({ className, ...props }: React.ComponentProps<"tr">) {
  return (
    <tr
      className={cn(
        "group relative transition-colors hover:bg-surface data-popup-open:bg-surface [&>td]:h-14 [&>td]:px-3",
        className,
      )}
      {...props}
    />
  )
}
