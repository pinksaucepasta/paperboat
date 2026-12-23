import { CaretRightIcon } from "@phosphor-icons/react/dist/ssr"
import { Facts, type Fact } from "@/components/page"

/** What only debugging needs, closed until it is asked for. */
export function Details({ rows }: { rows: Fact[] }) {
  return (
    <details className="group">
      <summary className="flex w-fit cursor-pointer list-none items-center gap-1.5 rounded-sm text-sm font-medium outline-none focus-visible:ring-2 focus-visible:ring-ring/30 [&::-webkit-details-marker]:hidden">
        Technical details
        <CaretRightIcon className="size-3.5 text-muted-foreground group-open:rotate-90" aria-hidden />
      </summary>
      <div className="pt-3">
        <Facts rows={rows} />
      </div>
    </details>
  )
}
