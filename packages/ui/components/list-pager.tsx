import { Button } from "@/components/ui/button"

/** Previous/Next under a server-paged list, with "51–100 of N"; nothing when one page holds it all. */
export function ListPager({
  page,
  size,
  count = size,
  total,
  capped,
  more = total !== undefined && page * size < total,
  go,
}: {
  page: number
  size: number
  /** Rows on this page, for a list whose end the total does not say. */
  count?: number
  /** Absent when the server does not count the list. */
  total?: number
  /** The server stopped counting at `total`. */
  capped?: boolean
  /** Whether a page follows, when the server says so itself. */
  more?: boolean
  go: (page: number) => void
}) {
  if (page === 1 && !more) return null
  const from = (page - 1) * size
  const to = total === undefined || capped ? from + count : Math.min(from + size, total)
  return (
    <nav className="flex items-center justify-end gap-3 py-3 text-sm text-muted-foreground" aria-label="Pages">
      <span className="tabular-nums" data-list-range>
        {from + 1}–{to}
        {total !== undefined && ` of ${total}${capped ? "+" : ""}`}
      </span>
      <Button variant="outline" size="sm" disabled={page === 1} onClick={() => go(page - 1)}>
        Previous
      </Button>
      <Button variant="outline" size="sm" disabled={!more} onClick={() => go(page + 1)}>
        Next
      </Button>
    </nav>
  )
}
